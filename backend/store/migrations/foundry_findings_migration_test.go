package migrations

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

// foundryFindings is decision discovery's schema, after the Slack bot scope.
const foundryFindings = 20261228000000

// foundryFindingsTables are the migration's tables, in drop order.
var foundryFindingsTables = []string{
	"foundry_finding_calls", "foundry_finding_visibility", "foundry_finding_spend", "foundry_findings_settings", "foundry_finding_hypotheses",
	"foundry_finding_series", "foundry_goals", "foundry_finding_candidates", "foundry_finding_proofs", "foundry_findings",
	"foundry_finding_measures", "foundry_finding_runs", "foundry_finding_owed",
}

// findingsDB is a database migrated to foundryFindings, with the helpers a
// CHECK test needs.
type findingsDB struct {
	t  *testing.T
	db *sql.DB
	n  int
}

func newFindingsDB(t *testing.T) *findingsDB {
	t.Helper()
	db := isolatedTestDB(t)
	if err := setup(db); err != nil {
		t.Fatal(err)
	}
	hostWorkspaces(t, db)
	if err := goose.UpTo(db, ".", foundryFindings); err != nil {
		t.Fatal(err)
	}
	return &findingsDB{t: t, db: db}
}

// insert writes one row of table with cols, a nil being NULL.
func (f *findingsDB) insert(table string, cols map[string]any) error {
	names := make([]string, 0, len(cols))
	for name := range cols {
		names = append(names, name)
	}
	sort.Strings(names)
	args := make([]any, len(names))
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i], args[i] = "`"+name+"`", cols[name]
	}
	_, err := f.db.Exec("INSERT INTO "+table+" ("+strings.Join(quoted, ", ")+") VALUES ("+strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")+")", args...)
	return err
}

// next is a number no earlier call returned, for keys.
func (f *findingsDB) next() int {
	f.n++
	return f.n
}

func with(base map[string]any, over map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

// jsonOfLength is a JSON object whose stored text (MySQL writes ": " after a
// key) is exactly n bytes.
func jsonOfLength(n int) string {
	return `{"a": "` + strings.Repeat("x", n-9) + `"}`
}

func (f *findingsDB) owed(over map[string]any) map[string]any {
	return with(map[string]any{"ontology_id": fmt.Sprintf("O%025d", f.next()), "workspace_id": "W1", "reason": "full", "due_at": time.Now().UTC()}, over)
}

func (f *findingsDB) run(over map[string]any) map[string]any {
	now := time.Now().UTC()
	return with(map[string]any{"id": fmt.Sprintf("R%025d", f.next()), "workspace_id": fmt.Sprintf("W%025d", f.next()), "ontology_id": fmt.Sprintf("O%025d", f.next()),
		"load_id": "L1", "load_rev": 1, "version_id": "V1", "asked_on": now, "reason": "full", "status": "running", "active_key": 1,
		"lease_owner": "w", "lease_until": now.Add(time.Minute)}, over)
}

func (f *findingsDB) measure(over map[string]any) map[string]any {
	k := f.next()
	return with(map[string]any{"ontology_id": "O1", "measure_key": fmt.Sprintf("%064d", k), "key_text": "count|T", "identity": "count|T",
		"family": "volume", "read_json": `{"start": 1}`, "answer_json": `{"n": 1}`, "answer_hash": strings.Repeat("a", 64), "basis": strings.Repeat("b", 64),
		"load_id": "L1", "load_rev": 1, "version_id": "V1", "asked_on": time.Now().UTC()}, over)
}

func (f *findingsDB) finding(over map[string]any) map[string]any {
	now := time.Now().UTC()
	return with(map[string]any{"ontology_id": "O1", "fingerprint": fmt.Sprintf("%064d", f.next()), "workspace_id": "W1", "kind": "insight",
		"family": "volume", "tab": "decisions", "origin": "detector", "challenge": "none", "status": "new", "score": 1, "relevance": 1,
		"magnitude": 1, "confidence": 1, "novelty": 1, "template": "t", "text_json": "[]", "body_json": "{}", "targets_json": "[]",
		"context_json": "[]", "read_keys": "[]", "quoted_docs": "[]", "first_run_id": "R1", "last_run_id": "R1", "last_load_id": "L1",
		"first_seen_at": now, "last_seen_at": now, "last_measured_at": now, "last_checked_at": now}, over)
}

// lead is a finding of kind lead, open.
func (f *findingsDB) lead(over map[string]any) map[string]any {
	return f.finding(with(map[string]any{"kind": "lead", "family": "hunt", "tab": "leads", "origin": "seeded", "goal_id": "G1",
		"subject_hash": strings.Repeat("h", 32), "subject_type": "Company", "subject_id": "c1", "criteria_rev": 1}, over))
}

func (f *findingsDB) goal(over map[string]any) map[string]any {
	return with(map[string]any{"id": fmt.Sprintf("G%025d", f.next()), "workspace_id": "W1", "ontology_id": "O1", "text": "grow"}, over)
}

func metricGoal(over map[string]any) map[string]any {
	return with(map[string]any{"kind": "metric", "metric_json": `{"q": 1}`, "metric_pointer": "/count"}, over)
}

func huntGoal(over map[string]any) map[string]any {
	return with(map[string]any{"kind": "hunt", "criteria_json": `{"c": 1}`, "criteria_rev": 1}, over)
}

func (f *findingsDB) series(over map[string]any) map[string]any {
	return with(map[string]any{"ontology_id": "O1", "series_id": fmt.Sprintf("%064d", f.next()), "workspace_id": "W1", "identity": "breaks|T|C",
		"point": "share", "family": "breaks", "unit": "percent", "basis": strings.Repeat("b", 64), "points": make([]byte, 17),
		"last_load_id": "L1", "last_load_rev": 1, "last_point_on": time.Now().UTC()}, over)
}

func (f *findingsDB) hypothesis(over map[string]any) map[string]any {
	return with(map[string]any{"ontology_id": "O1", "fingerprint": fmt.Sprintf("%064d", f.next()), "workspace_id": "W1", "origin": "detector",
		"test_kind": "series_trend", "test_json": `{"series": "s"}`, "series_id": strings.Repeat("s", 64), "state": "watching",
		"registered_at": time.Now().UTC(), "registered_point": time.Now().UTC(), "registered_load_id": "L1", "registered_load_rev": 1,
		"quoted_docs": "[]", "evals": "[]"}, over)
}

type checkCase struct {
	name  string
	table string
	cols  map[string]any
}

// refuses runs each case and says which the table took.
func (f *findingsDB) refuses(cases []checkCase) {
	f.t.Helper()
	for _, c := range cases {
		if err := f.insert(c.table, c.cols); err == nil {
			f.t.Errorf("%s: %s took a row it must refuse", c.table, c.name)
		}
	}
}

// accepts runs each case and reports the table refusing it.
func (f *findingsDB) accepts(cases []checkCase) {
	f.t.Helper()
	for _, c := range cases {
		if err := f.insert(c.table, c.cols); err != nil {
			f.t.Errorf("%s: %s refused a valid row: %v", c.table, c.name, err)
		}
	}
}

// The tables' CHECKs, on one migrated database: each test inserts rows of keys
// of its own.
func TestFoundryFindingsChecks(t *testing.T) {
	f := newFindingsDB(t)
	for name, check := range map[string]func(*testing.T, *findingsDB){
		"owed and runs": checkOwedAndRuns, "measures": checkMeasures, "findings": checkFindings, "candidates": checkCandidates,
		"goals": checkGoals, "series": checkSeries, "hypotheses": checkHypotheses, "settings, spend and jobs": checkSettingsSpendAndJobs,
	} {
		t.Run(name, func(t *testing.T) { check(t, f) })
	}
}

func TestFoundryFindingsMigrationIsDDLOnly(t *testing.T) {
	raw, err := FS.ReadFile("20261228000000_foundry_findings.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		if up := strings.ToUpper(line); strings.Contains(up, "DELETE FROM") || strings.Contains(up, "UPDATE FOUNDRY") || strings.Contains(up, "INSERT INTO") {
			t.Fatalf("DML in the migration: %s", line)
		}
	}
}

func checkOwedAndRuns(t *testing.T, f *findingsDB) {
	now := time.Now().UTC()
	f.accepts([]checkCase{
		{"an owed ontology", "foundry_finding_owed", f.owed(nil)},
		{"a held one", "foundry_finding_owed", f.owed(map[string]any{"held": "enrichment_purge"})},
		{"a leased one", "foundry_finding_owed", f.owed(map[string]any{"lease_owner": "w", "lease_until": now, "cursor": "k"})},
		{"a recheck", "foundry_finding_owed", f.owed(map[string]any{"reason": "recheck"})},
		{"a running run", "foundry_finding_runs", f.run(nil)},
		{"a published run", "foundry_finding_runs", f.run(map[string]any{"status": "published", "active_key": nil, "lease_owner": nil, "lease_until": nil, "finished_at": now})},
		{"a run whose agent ran", "foundry_finding_runs", f.run(map[string]any{"agent": "ran", "agent_reason": "ok"})},
	})
	ended := map[string]any{"status": "failed", "active_key": nil, "lease_owner": nil, "lease_until": nil, "finished_at": now}
	f.refuses([]checkCase{
		{"an owed reason of none", "foundry_finding_owed", f.owed(map[string]any{"reason": "nightly"})},
		{"an unknown hold", "foundry_finding_owed", f.owed(map[string]any{"held": "paused"})},
		{"a lease owner with no end", "foundry_finding_owed", f.owed(map[string]any{"lease_owner": "w"})},
		{"a lease end with no owner", "foundry_finding_owed", f.owed(map[string]any{"lease_until": now})},
		{"a run reason of none", "foundry_finding_runs", f.run(map[string]any{"reason": "nightly"})},
		{"an unknown run status", "foundry_finding_runs", f.run(map[string]any{"status": "done"})},
		{"an unknown agent state", "foundry_finding_runs", f.run(map[string]any{"agent": "thinking"})},
		{"an agent reason with no agent", "foundry_finding_runs", f.run(map[string]any{"agent_reason": "x"})},
		{"a running run with no active key", "foundry_finding_runs", f.run(map[string]any{"active_key": nil})},
		{"a running run with no lease", "foundry_finding_runs", f.run(map[string]any{"lease_owner": nil, "lease_until": nil})},
		{"a running run that finished", "foundry_finding_runs", f.run(map[string]any{"finished_at": now})},
		{"an ended run with an active key", "foundry_finding_runs", f.run(with(ended, map[string]any{"active_key": 1}))},
		{"an ended run with a lease", "foundry_finding_runs", f.run(with(ended, map[string]any{"lease_owner": "w", "lease_until": now}))},
		{"an ended run that never finished", "foundry_finding_runs", f.run(with(ended, map[string]any{"finished_at": nil}))},
		{"a lease owner with no end", "foundry_finding_runs", f.run(map[string]any{"lease_until": nil})},
	})
	// One running run an ontology, whatever its load.
	first := f.run(nil)
	if err := f.insert("foundry_finding_runs", first); err != nil {
		t.Fatal(err)
	}
	second := f.run(map[string]any{"ontology_id": first["ontology_id"]})
	if err := f.insert("foundry_finding_runs", second); err == nil {
		t.Fatal("a second running run of one ontology was stored")
	}
	second = f.run(map[string]any{"workspace_id": first["workspace_id"]})
	if err := f.insert("foundry_finding_runs", second); err == nil {
		t.Fatal("a second running run of one workspace was stored")
	}
	second = f.run(with(ended, map[string]any{"ontology_id": first["ontology_id"], "workspace_id": first["workspace_id"]}))
	if err := f.insert("foundry_finding_runs", second); err != nil {
		t.Fatalf("an ended run beside a running one: %v", err)
	}
}

func checkMeasures(t *testing.T, f *findingsDB) {
	prev := map[string]any{"prev_read_json": `{"start": 0}`, "prev_answer_json": `{"n": 0}`, "prev_answer_hash": strings.Repeat("c", 64),
		"prev_unfilled": false, "prev_time_dependent": false, "prev_basis": strings.Repeat("b", 64), "prev_load_id": "L0", "prev_load_rev": 1,
		"prev_version_id": "V0", "prev_asked_on": time.Now().UTC(), "prev_measured_at": time.Now().UTC()}
	failed := map[string]any{"answer_json": nil, "answer_hash": nil, "failure": "too_broad"}
	f.accepts([]checkCase{
		{"an answered measure", "foundry_finding_measures", f.measure(nil)},
		{"one with a previous answer", "foundry_finding_measures", f.measure(prev)},
		{"a failed one", "foundry_finding_measures", f.measure(failed)},
		{"an answer of exactly 8 KiB", "foundry_finding_measures", f.measure(map[string]any{"answer_json": jsonOfLength(8192)})},
		{"a previous answer of exactly 8 KiB", "foundry_finding_measures", f.measure(with(prev, map[string]any{"prev_answer_json": jsonOfLength(8192)}))},
	})
	f.refuses([]checkCase{
		{"an answer and a failure", "foundry_finding_measures", f.measure(map[string]any{"failure": "too_broad"})},
		{"neither", "foundry_finding_measures", f.measure(map[string]any{"answer_json": nil, "answer_hash": nil})},
		{"an answer with no hash", "foundry_finding_measures", f.measure(map[string]any{"answer_hash": nil})},
		{"a hash with no answer", "foundry_finding_measures", f.measure(with(failed, map[string]any{"answer_hash": strings.Repeat("a", 64)}))},
		{"a failure of no code", "foundry_finding_measures", f.measure(with(failed, map[string]any{"failure": ""}))},
		{"an unfilled failure", "foundry_finding_measures", f.measure(with(failed, map[string]any{"unfilled": true}))},
		{"an answer past 8 KiB", "foundry_finding_measures", f.measure(map[string]any{"answer_json": jsonOfLength(8193)})},
		{"a read past 16 KiB", "foundry_finding_measures", f.measure(map[string]any{"read_json": jsonOfLength(16385)})},
		{"a previous answer past 8 KiB", "foundry_finding_measures", f.measure(with(prev, map[string]any{"prev_answer_json": jsonOfLength(8193)}))},
		{"half a previous answer: its load alone", "foundry_finding_measures", f.measure(map[string]any{"prev_load_id": "L0"})},
		{"half a previous answer: no load", "foundry_finding_measures", f.measure(with(prev, map[string]any{"prev_load_id": nil}))},
		{"half a previous answer: no basis", "foundry_finding_measures", f.measure(with(prev, map[string]any{"prev_basis": nil}))},
		{"half a previous answer: no day", "foundry_finding_measures", f.measure(with(prev, map[string]any{"prev_asked_on": nil}))},
		{"a previous failure", "foundry_finding_measures", f.measure(with(prev, map[string]any{"prev_answer_json": nil, "prev_answer_hash": nil}))},
	})
	dup := f.measure(nil)
	if err := f.insert("foundry_finding_measures", dup); err != nil {
		t.Fatal(err)
	}
	if err := f.insert("foundry_finding_measures", dup); err == nil {
		t.Fatal("a key's second row was stored")
	}
}

func checkFindings(t *testing.T, f *findingsDB) {
	now := time.Now().UTC()
	stale := map[string]any{"status": "stale", "was_status": "new", "stale_reason": "not_refound", "stale_at": now}
	acknowledged := map[string]any{"status": "acknowledged", "decided_by": "U1", "decided_at": now}
	accepted := map[string]any{"kind": "decision", "status": "accepted", "decided_by": "U1", "decided_at": now, "accepted_option": "o1", "accepted_proof_hash": strings.Repeat("p", 64)}
	dismissed := map[string]any{"status": "dismissed", "decided_by": "U1", "decided_at": now, "magnitude_at_dismissal": 0.4, "targets_at_dismissal": `["a"]`}
	dismissedLead := map[string]any{"status": "dismissed", "decided_by": "U1", "decided_at": now, "subject_id": nil, "dismiss_reason": "not_a_fit"}
	f.accepts([]checkCase{
		{"a new insight", "foundry_findings", f.finding(nil)},
		{"every kind", "foundry_findings", f.finding(map[string]any{"kind": "change", "family": "mix", "tab": "health", "origin": "agent", "challenge": "challenged"})},
		{"an emerging one", "foundry_findings", f.finding(map[string]any{"kind": "emerging", "family": "long_trend", "challenge": "survived"})},
		{"an acknowledged one", "foundry_findings", f.finding(acknowledged)},
		{"an accepted decision", "foundry_findings", f.finding(accepted)},
		{"a stale one that was new", "foundry_findings", f.finding(stale)},
		{"a stale one that was acknowledged", "foundry_findings", f.finding(with(acknowledged, with(stale, map[string]any{"status": "stale", "was_status": "acknowledged", "stale_detail": `{"a": 1}`})))},
		{"a stale one that was accepted", "foundry_findings", f.finding(with(accepted, with(stale, map[string]any{"status": "stale", "was_status": "accepted"})))},
		{"a dismissed insight", "foundry_findings", f.finding(dismissed)},
		{"an open lead", "foundry_findings", f.lead(nil)},
		{"a lead ranked", "foundry_findings", f.lead(map[string]any{"rank_value": 3.5})},
		{"a lead following up", "foundry_findings", f.lead(acknowledged)},
		{"a stale lead", "foundry_findings", f.lead(stale)},
		{"a dismissed lead keeping no subject", "foundry_findings", f.lead(dismissedLead)},
		{"a dismissed lead with its success date", "foundry_findings", f.lead(with(dismissedLead, map[string]any{"dismiss_reason": "already_handled", "success_on_at_dismissal": now}))},
		{"a text of exactly 4 KiB", "foundry_findings", f.finding(map[string]any{"text_json": jsonOfLength(4096)})},
		{"a body of exactly 16 KiB", "foundry_findings", f.finding(map[string]any{"body_json": jsonOfLength(16384)})},
		{"a context of exactly 64 KiB", "foundry_findings", f.finding(map[string]any{"context_json": jsonOfLength(65536)})},
	})
	f.refuses([]checkCase{
		{"an unknown kind", "foundry_findings", f.finding(map[string]any{"kind": "alert"})},
		{"an unknown family", "foundry_findings", f.finding(map[string]any{"family": "vibes"})},
		{"an unknown tab", "foundry_findings", f.finding(map[string]any{"tab": "inbox"})},
		{"an unknown origin", "foundry_findings", f.finding(map[string]any{"origin": "human"})},
		{"an unknown challenge", "foundry_findings", f.finding(map[string]any{"challenge": "failed"})},
		{"an unknown status", "foundry_findings", f.finding(map[string]any{"status": "closed"})},
		{"an accepted insight", "foundry_findings", f.finding(with(accepted, map[string]any{"kind": "insight"}))},
		{"an accepted decision with no option", "foundry_findings", f.finding(with(accepted, map[string]any{"accepted_option": nil}))},
		{"an option with no proof hash", "foundry_findings", f.finding(with(accepted, map[string]any{"accepted_proof_hash": nil}))},
		{"an option on a new decision", "foundry_findings", f.finding(map[string]any{"kind": "decision", "accepted_option": "o1", "accepted_proof_hash": strings.Repeat("p", 64)})},
		{"a stale one with no earlier status", "foundry_findings", f.finding(with(stale, map[string]any{"was_status": nil}))},
		{"a stale one with no reason", "foundry_findings", f.finding(with(stale, map[string]any{"stale_reason": nil}))},
		{"a stale one with no day", "foundry_findings", f.finding(with(stale, map[string]any{"stale_at": nil}))},
		{"a stale one that was stale", "foundry_findings", f.finding(with(stale, map[string]any{"was_status": "stale"}))},
		{"a stale one that was dismissed", "foundry_findings", f.finding(with(stale, map[string]any{"was_status": "dismissed"}))},
		{"an earlier status on a new one", "foundry_findings", f.finding(map[string]any{"was_status": "new"})},
		{"a stale reason on a new one", "foundry_findings", f.finding(map[string]any{"stale_reason": "not_refound"})},
		{"a stale detail on a new one", "foundry_findings", f.finding(map[string]any{"stale_detail": `{"a": 1}`})},
		{"a stale day on a new one", "foundry_findings", f.finding(map[string]any{"stale_at": now})},
		{"a decider with no day", "foundry_findings", f.finding(with(acknowledged, map[string]any{"decided_at": nil}))},
		{"a day with no decider", "foundry_findings", f.finding(with(acknowledged, map[string]any{"decided_by": nil}))},
		{"an acknowledged one nobody acknowledged", "foundry_findings", f.finding(map[string]any{"status": "acknowledged"})},
		{"a new one with a decider", "foundry_findings", f.finding(map[string]any{"decided_by": "U1", "decided_at": now})},
		{"a stale new one with a decider", "foundry_findings", f.finding(with(stale, map[string]any{"decided_by": "U1", "decided_at": now}))},
		{"a stale acknowledged one with no decider", "foundry_findings", f.finding(with(stale, map[string]any{"was_status": "acknowledged"}))},
		{"a magnitude with no targets", "foundry_findings", f.finding(with(dismissed, map[string]any{"targets_at_dismissal": nil}))},
		{"targets with no magnitude", "foundry_findings", f.finding(with(dismissed, map[string]any{"magnitude_at_dismissal": nil}))},
		{"a magnitude on an open finding", "foundry_findings", f.finding(map[string]any{"magnitude_at_dismissal": 0.4, "targets_at_dismissal": `[]`})},
		{"a magnitude on a dismissed lead", "foundry_findings", f.lead(with(dismissedLead, map[string]any{"magnitude_at_dismissal": 0.4, "targets_at_dismissal": `[]`}))},
		{"a lead with no subject hash", "foundry_findings", f.lead(map[string]any{"subject_hash": nil})},
		{"a lead with no subject type", "foundry_findings", f.lead(map[string]any{"subject_type": nil})},
		{"a lead with no criteria revision", "foundry_findings", f.lead(map[string]any{"criteria_rev": nil})},
		{"a lead with no goal", "foundry_findings", f.lead(map[string]any{"goal_id": nil})},
		{"an open lead with no subject", "foundry_findings", f.lead(map[string]any{"subject_id": nil})},
		{"an insight with a subject hash", "foundry_findings", f.finding(map[string]any{"subject_hash": strings.Repeat("h", 32)})},
		{"an insight with a subject type", "foundry_findings", f.finding(map[string]any{"subject_type": "Company"})},
		{"an insight with a criteria revision", "foundry_findings", f.finding(map[string]any{"criteria_rev": 1})},
		{"an insight with a subject id", "foundry_findings", f.finding(map[string]any{"subject_id": "c1"})},
		{"an insight with a rank", "foundry_findings", f.finding(map[string]any{"rank_value": 1.5})},
		{"a dismissed lead keeping its subject", "foundry_findings", f.lead(with(dismissedLead, map[string]any{"subject_id": "c1"}))},
		{"a dismissed lead with no reason", "foundry_findings", f.lead(with(dismissedLead, map[string]any{"dismiss_reason": nil}))},
		{"a dismissed lead with an unknown reason", "foundry_findings", f.lead(with(dismissedLead, map[string]any{"dismiss_reason": "boring"}))},
		{"a reason on an open lead", "foundry_findings", f.lead(map[string]any{"dismiss_reason": "not_a_fit"})},
		{"a reason on a dismissed insight", "foundry_findings", f.finding(with(dismissed, map[string]any{"dismiss_reason": "not_a_fit"}))},
		{"a success date on an open lead", "foundry_findings", f.lead(map[string]any{"success_on_at_dismissal": now})},
		{"a success date on a dismissed insight", "foundry_findings", f.finding(with(dismissed, map[string]any{"success_on_at_dismissal": now}))},
		{"a text past 4 KiB", "foundry_findings", f.finding(map[string]any{"text_json": jsonOfLength(4097)})},
		{"a body past 16 KiB", "foundry_findings", f.finding(map[string]any{"body_json": jsonOfLength(16385)})},
		{"a context past 64 KiB", "foundry_findings", f.finding(map[string]any{"context_json": jsonOfLength(65537)})},
	})
	f.accepts([]checkCase{
		{"a proof of exactly 256 KiB", "foundry_finding_proofs", map[string]any{"ontology_id": "O1", "fingerprint": strings.Repeat("a", 64),
			"proof_json": strings.Repeat("x", 262144), "proof_hash": strings.Repeat("b", 64), "asked_on": now}},
	})
	f.refuses([]checkCase{
		{"a proof past 256 KiB", "foundry_finding_proofs", map[string]any{"ontology_id": "O1", "fingerprint": strings.Repeat("c", 64),
			"proof_json": strings.Repeat("x", 262145), "proof_hash": strings.Repeat("b", 64), "asked_on": now}},
	})
}

func checkCandidates(t *testing.T, f *findingsDB) {
	cand := func(over map[string]any) map[string]any {
		return with(map[string]any{"run_id": "R1", "seq": f.next(), "ontology_id": "O1", "lens": "risk", "verdict": "verified", "candidate_json": `{"a": 1}`}, over)
	}
	f.accepts([]checkCase{
		{"a verified candidate", "foundry_finding_candidates", cand(nil)},
		{"a hunt's rejected one", "foundry_finding_candidates", cand(map[string]any{"lens": "hunt:G1", "verdict": "rejected", "reason": "bad_shape"})},
		{"a candidate of exactly 16 KiB", "foundry_finding_candidates", cand(map[string]any{"candidate_json": jsonOfLength(16384)})},
	})
	f.refuses([]checkCase{
		{"an unknown verdict", "foundry_finding_candidates", cand(map[string]any{"verdict": "maybe"})},
		{"a candidate past 16 KiB", "foundry_finding_candidates", cand(map[string]any{"candidate_json": jsonOfLength(16385)})},
	})
	if err := f.insert("foundry_finding_candidates", cand(map[string]any{"seq": 900000})); err != nil {
		t.Fatal(err)
	}
	if err := f.insert("foundry_finding_candidates", cand(map[string]any{"seq": 900000})); err == nil {
		t.Fatal("a run's candidate seq was stored twice")
	}
}

func checkGoals(t *testing.T, f *findingsDB) {
	now := time.Now().UTC()
	hunt := map[string]any{"hunt_due_at": now, "h1_due_at": now, "hunt_mark": `{}`, "hunt_cursor": `{}`, "last_hunt_run_id": "R1", "last_hunt": `{}`,
		"variants_json": `{}`, "dismiss_seq": 3}
	f.accepts([]checkCase{
		{"an unmeasured goal", "foundry_goals", f.goal(nil)},
		{"a metric goal", "foundry_goals", f.goal(metricGoal(nil))},
		{"one with a target", "foundry_goals", f.goal(metricGoal(map[string]any{"target_value": "12.5", "target_direction": "increase", "target_by": now}))},
		{"one with a target and no day", "foundry_goals", f.goal(metricGoal(map[string]any{"target_value": "0", "target_direction": "hold"}))},
		{"a hunt goal", "foundry_goals", f.goal(huntGoal(hunt))},
		{"an archived hunt goal", "foundry_goals", f.goal(huntGoal(map[string]any{"status": "archived", "variants_json": `{}`}))},
		{"a criteria of exactly 32 KiB", "foundry_goals", f.goal(huntGoal(map[string]any{"criteria_json": jsonOfLength(32768)}))},
		{"variants of exactly 32 KiB", "foundry_goals", f.goal(huntGoal(map[string]any{"variants_json": jsonOfLength(32768)}))},
		{"a text of 1,000 characters", "foundry_goals", f.goal(map[string]any{"text": strings.Repeat("é", 1000)})},
	})
	f.refuses([]checkCase{
		{"an unknown kind", "foundry_goals", f.goal(map[string]any{"kind": "wish"})},
		{"an unknown status", "foundry_goals", f.goal(map[string]any{"status": "deleted"})},
		{"a blank text", "foundry_goals", f.goal(map[string]any{"text": "   "})},
		{"a text of 1,001 characters", "foundry_goals", f.goal(map[string]any{"text": strings.Repeat("x", 1001)})},
		{"a metric with no query", "foundry_goals", f.goal(metricGoal(map[string]any{"metric_json": nil}))},
		{"a metric with no pointer", "foundry_goals", f.goal(metricGoal(map[string]any{"metric_pointer": nil}))},
		{"a query on an unmeasured goal", "foundry_goals", f.goal(map[string]any{"metric_json": `{"q": 1}`})},
		{"a pointer on an unmeasured goal", "foundry_goals", f.goal(map[string]any{"metric_pointer": "/count"})},
		{"a query on a hunt", "foundry_goals", f.goal(huntGoal(map[string]any{"metric_json": `{"q": 1}`, "metric_pointer": "/count"}))},
		{"a hunt with no criteria", "foundry_goals", f.goal(huntGoal(map[string]any{"criteria_json": nil}))},
		{"criteria on an unmeasured goal", "foundry_goals", f.goal(map[string]any{"criteria_json": `{"c": 1}`})},
		{"criteria on a metric", "foundry_goals", f.goal(metricGoal(map[string]any{"criteria_json": `{"c": 1}`}))},
		{"a hunt of revision 0", "foundry_goals", f.goal(huntGoal(map[string]any{"criteria_rev": 0}))},
		{"a metric with a revision", "foundry_goals", f.goal(metricGoal(map[string]any{"criteria_rev": 1}))},
		{"an unmeasured goal with a revision", "foundry_goals", f.goal(map[string]any{"criteria_rev": 1})},
		{"a target value with no direction", "foundry_goals", f.goal(metricGoal(map[string]any{"target_value": "1"}))},
		{"a target direction with no value", "foundry_goals", f.goal(metricGoal(map[string]any{"target_direction": "increase"}))},
		{"a target day with no target", "foundry_goals", f.goal(metricGoal(map[string]any{"target_by": now}))},
		{"a target on a hunt", "foundry_goals", f.goal(huntGoal(map[string]any{"target_value": "1", "target_direction": "increase"}))},
		{"a target on an unmeasured goal", "foundry_goals", f.goal(map[string]any{"target_value": "1", "target_direction": "increase"})},
		{"an unknown direction", "foundry_goals", f.goal(metricGoal(map[string]any{"target_value": "1", "target_direction": "sideways"}))},
		{"a hunt's due day on a metric", "foundry_goals", f.goal(metricGoal(map[string]any{"hunt_due_at": now}))},
		{"a hunt's mark on an unmeasured goal", "foundry_goals", f.goal(map[string]any{"hunt_mark": `{}`})},
		{"a dismissal count on a metric", "foundry_goals", f.goal(metricGoal(map[string]any{"dismiss_seq": 1}))},
		{"an archived goal still due", "foundry_goals", f.goal(huntGoal(map[string]any{"status": "archived", "hunt_due_at": now}))},
		{"an archived goal with a pass due", "foundry_goals", f.goal(huntGoal(map[string]any{"status": "archived", "h1_due_at": now}))},
		{"criteria past 32 KiB", "foundry_goals", f.goal(huntGoal(map[string]any{"criteria_json": jsonOfLength(32769)}))},
		{"variants past 32 KiB", "foundry_goals", f.goal(huntGoal(map[string]any{"variants_json": jsonOfLength(32769)}))},
	})
}

func checkSeries(t *testing.T, f *findingsDB) {
	f.accepts([]checkCase{
		{"an empty history", "foundry_finding_series", f.series(map[string]any{"points": []byte{1}})},
		{"one point", "foundry_finding_series", f.series(map[string]any{"points": make([]byte, 17)})},
		{"the longest history", "foundry_finding_series", f.series(map[string]any{"points": make([]byte, 4449)})},
		{"an unplanned series", "foundry_finding_series", f.series(map[string]any{"unplanned_since": time.Now().UTC(), "reset_at": time.Now().UTC(), "keep_rank": 0})},
	})
	f.refuses([]checkCase{
		{"no bytes at all", "foundry_finding_series", f.series(map[string]any{"points": []byte{}})},
		{"a point cut short", "foundry_finding_series", f.series(map[string]any{"points": make([]byte, 16)})},
		{"a point cut short by one", "foundry_finding_series", f.series(map[string]any{"points": make([]byte, 32)})},
		{"two bytes", "foundry_finding_series", f.series(map[string]any{"points": make([]byte, 2)})},
		{"a point too many", "foundry_finding_series", f.series(map[string]any{"points": make([]byte, 4465)})},
		{"a rank past 4", "foundry_finding_series", f.series(map[string]any{"keep_rank": 5})},
	})
	// The column holds no more than the checked size, whatever the check says.
	if err := f.insert("foundry_finding_series", f.series(map[string]any{"points": make([]byte, 4450)})); err == nil {
		t.Fatal("a history of 4,450 bytes was stored")
	}
}

func checkHypotheses(t *testing.T, f *findingsDB) {
	now := time.Now().UTC()
	watch := map[string]any{"origin": "lens", "lens": "risk", "test_kind": "watch", "series_id": nil}
	promoted := map[string]any{"state": "emerging", "promoted_at": now}
	f.accepts([]checkCase{
		{"a watching series trend", "foundry_finding_hypotheses", f.hypothesis(nil)},
		{"a series shift", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"test_kind": "series_shift"})},
		{"a lens's watch", "foundry_finding_hypotheses", f.hypothesis(watch)},
		{"a hunter's watch", "foundry_finding_hypotheses", f.hypothesis(with(watch, map[string]any{"origin": "hunter", "lens": nil, "goal_id": "G1"}))},
		{"an emerging one", "foundry_finding_hypotheses", f.hypothesis(promoted)},
		{"a dismissed one", "foundry_finding_hypotheses", f.hypothesis(with(promoted, map[string]any{"state": "dismissed", "dismissed_magnitude": 0.2, "ended_at": now}))},
		{"a dropped one", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"state": "dropped", "drop_reason": "faded", "ended_at": now})},
		{"a dropped one that had been promoted", "foundry_finding_hypotheses", f.hypothesis(with(promoted, map[string]any{"state": "dropped", "drop_reason": "series_reset", "ended_at": now}))},
		{"a test of exactly 16 KiB", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"test_json": jsonOfLength(16384)})},
		{"evals of exactly 32 KiB", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"evals": jsonOfLength(32768)})},
	})
	for _, reason := range []string{"failed", "futile", "expired", "faded", "series_reset", "schema_gone", "source_gone", "unreadable", "goal_archived", "crowded_out", "rejected"} {
		f.accepts([]checkCase{{"a drop for " + reason, "foundry_finding_hypotheses", f.hypothesis(map[string]any{"state": "dropped", "drop_reason": reason, "ended_at": now})}})
	}
	f.refuses([]checkCase{
		{"an unknown origin", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"origin": "human"})},
		{"a lens's origin with no lens", "foundry_finding_hypotheses", f.hypothesis(with(watch, map[string]any{"lens": nil}))},
		{"a detector with a lens", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"lens": "risk"})},
		{"a hunter with no goal", "foundry_finding_hypotheses", f.hypothesis(with(watch, map[string]any{"origin": "hunter", "lens": nil}))},
		{"an unknown test kind", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"test_kind": "guess"})},
		{"a watch with a series", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"test_kind": "watch"})},
		{"a series test with no series", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"series_id": nil})},
		{"an unknown state", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"state": "sleeping"})},
		{"a dropped one with no reason", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"state": "dropped", "ended_at": now})},
		{"a reason on a watching one", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"drop_reason": "faded"})},
		{"an unknown reason", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"state": "dropped", "drop_reason": "bored", "ended_at": now})},
		{"a watching one promoted", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"promoted_at": now})},
		{"an emerging one never promoted", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"state": "emerging"})},
		{"a dismissed one with no magnitude", "foundry_finding_hypotheses", f.hypothesis(with(promoted, map[string]any{"state": "dismissed", "ended_at": now}))},
		{"a magnitude on an emerging one", "foundry_finding_hypotheses", f.hypothesis(with(promoted, map[string]any{"dismissed_magnitude": 0.2}))},
		{"a dismissed one with no end", "foundry_finding_hypotheses", f.hypothesis(with(promoted, map[string]any{"state": "dismissed", "dismissed_magnitude": 0.2}))},
		{"a dropped one with no end", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"state": "dropped", "drop_reason": "faded"})},
		{"an end on a watching one", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"ended_at": now})},
		{"a test past 16 KiB", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"test_json": jsonOfLength(16385)})},
		{"evals past 32 KiB", "foundry_finding_hypotheses", f.hypothesis(map[string]any{"evals": jsonOfLength(32769)})},
	})
}

// callRow is a call of kind by U1 in workspace W1, with a subject if one is given.
func callRow(kind string, subject ...string) map[string]any {
	row := map[string]any{"workspace_id": "W1", "ontology_id": "O1", "kind": kind, "user_id": "U1"}
	if len(subject) > 0 {
		row["subject"] = subject[0]
	}
	return row
}

func checkSettingsSpendAndJobs(t *testing.T, f *findingsDB) {
	spend := func(over map[string]any) map[string]any {
		return with(map[string]any{"workspace_id": "W1", "month": "2026-11", "ontology_id": fmt.Sprintf("O%025d", f.next()), "component": "swarm"}, over)
	}
	settings := func(over map[string]any) map[string]any {
		return with(map[string]any{"workspace_id": fmt.Sprintf("W%025d", f.next())}, over)
	}
	f.accepts([]checkCase{
		{"default settings", "foundry_findings_settings", settings(nil)},
		{"settings with a cap", "foundry_findings_settings", settings(map[string]any{"monthly_usd_micros": 0, "muted_families": `["mix"]`, "agent_enabled": true})},
		{"a swarm's spend", "foundry_finding_spend", spend(nil)},
		{"a hunt's spend", "foundry_finding_spend", spend(map[string]any{"component": "hunt", "settled_usd_micros": 5, "reserved_usd_micros": 7})},
		{"a draft's spend", "foundry_finding_spend", spend(map[string]any{"component": "draft", "month": "2026-12"})},
		{"a partial grantee's counts", "foundry_finding_visibility", map[string]any{"ontology_id": "O1", "visibility_hash": strings.Repeat("v", 64), "workspace_id": "W1", "run_id": "R1", "counts": `{}`}},
		{"a draft call", "foundry_finding_calls", callRow("draft")},
		{"a run asked for", "foundry_finding_calls", callRow("run")},
		{"a check of a finding", "foundry_finding_calls", callRow("check", strings.Repeat("f", 64))},
		{"Hunt now of a goal", "foundry_finding_calls", callRow("discover", "G1")},
	})
	f.refuses([]checkCase{
		{"an unknown call kind", "foundry_finding_calls", callRow("retry")},
		{"a call of nobody", "foundry_finding_calls", with(callRow("draft"), map[string]any{"user_id": ""})},
		{"a check of nothing", "foundry_finding_calls", callRow("check")},
		{"Hunt now of no goal", "foundry_finding_calls", callRow("discover")},
		{"a subject on a draft", "foundry_finding_calls", callRow("draft", "x")},
		{"a cap below nothing", "foundry_findings_settings", settings(map[string]any{"monthly_usd_micros": -1})},
		{"muted families that are no list", "foundry_findings_settings", settings(map[string]any{"muted_families": `{"mix": true}`})},
		{"an unknown component", "foundry_finding_spend", spend(map[string]any{"component": "refuter"})},
		{"settled below nothing", "foundry_finding_spend", spend(map[string]any{"settled_usd_micros": -1})},
		{"reserved below nothing", "foundry_finding_spend", spend(map[string]any{"reserved_usd_micros": -1})},
		{"a month of 13", "foundry_finding_spend", spend(map[string]any{"month": "2026-13"})},
		{"a month of 0", "foundry_finding_spend", spend(map[string]any{"month": "2026-00"})},
		{"a month with a short year", "foundry_finding_spend", spend(map[string]any{"month": "26-11"})},
		{"a month with a day", "foundry_finding_spend", spend(map[string]any{"month": "2026-11-01"})},
	})
	same := spend(nil)
	if err := f.insert("foundry_finding_spend", same); err != nil {
		t.Fatal(err)
	}
	if err := f.insert("foundry_finding_spend", same); err == nil {
		t.Fatal("a component's month was stored twice")
	}
	if err := f.insert("foundry_finding_spend", with(same, map[string]any{"component": "hunt"})); err != nil {
		t.Fatalf("a second component of the month: %v", err)
	}

	// foundry_load_jobs.unchecked_types holds a list of types or nothing.
	job := func(id string, unchecked any) error {
		_, err := f.db.Exec(`INSERT INTO foundry_load_jobs (id, workspace_id, ontology_id, version_id, load_id, kind, status, phase, unchecked_types)
VALUES (?, 'W1', 'O1', 'V1', ?, 'extract', 'succeeded', 'finishing', ?)`, id, id, unchecked)
		return err
	}
	if err := job("J1", nil); err != nil {
		t.Fatalf("a job with no unchecked types: %v", err)
	}
	if err := job("J2", `["Invoice", "Ticket"]`); err != nil {
		t.Fatalf("a job with unchecked types: %v", err)
	}
	if err := job("J3", `{"Invoice": true}`); err == nil {
		t.Fatal("unchecked types that are no list were stored")
	}
}

// On a host that names checks as MySQL does and on one that names them as
// Vitess does: the finding_opened trigger needs its target and its cursor like
// every event trigger and the earlier kinds are as they were; the Down drops
// every table and the column, and the Up after it builds them again.
func TestFoundryFindingsMigrationOnBothHosts(t *testing.T) {
	for _, vitess := range []bool{true, false} {
		t.Run(map[bool]string{true: "vitess names", false: "mysql names"}[vitess], func(t *testing.T) {
			db := isolatedTestDB(t)
			if err := setup(db); err != nil {
				t.Fatal(err)
			}
			hostWorkspaces(t, db)
			if err := goose.UpTo(db, ".", foundryAutomationReviewsWaiting); err != nil {
				t.Fatal(err)
			}
			if vitess {
				vitessChecks(t, db, "foundry_automations")
			}
			exec := func(query string, args ...any) error {
				_, err := db.Exec(query, args...)
				return err
			}
			insert := func(id, kind string, target any, cursor bool) error {
				cursorAt := "NULL"
				if cursor {
					cursorAt = "NOW(6)"
				}
				return exec(`INSERT INTO foundry_automations (id, workspace_id, owner_user_id, name, description, spec, revision, spec_revision,
  approved_spec_revision, approved_at, trigger_kind, trigger_target, status, cursor_at, client_token)
VALUES (?, 'WS1', 'U1', 'Findings', '', '{}', 1, 1, 1, NOW(6), ?, ?, 'active', `+cursorAt+`, ?)`, id, kind, target, id)
			}
			if err := insert("A0", "finding_opened", "ONT1", true); err == nil {
				t.Fatal("a finding_opened automation was stored before the migration")
			}
			if vitess {
				vitessChecks(t, db, "foundry_load_jobs")
			}
			if err := goose.UpTo(db, ".", foundryFindings); err != nil {
				t.Fatalf("up: %v", err)
			}
			for _, prefix := range []string{"foundry_automations_trigger_ch", "foundry_automations_cursor_ch"} {
				if got := automationKindChecks(t, db, prefix); len(got) != 1 || got[0] != prefix+"k" {
					t.Fatalf("checks %v of %s, want only the wide one", got, prefix)
				}
			}
			if err := insert("A1", "finding_opened", "ONT1", true); err != nil {
				t.Fatalf("an active finding_opened automation: %v", err)
			}
			if err := insert("A2", "finding_opened", "ONT1", false); err == nil {
				t.Fatal("an active finding_opened automation was stored without its cursor")
			}
			if err := insert("A3", "finding_opened", nil, true); err == nil {
				t.Fatal("a finding_opened automation was stored without its target")
			}
			if err := insert("A4", "finding_seen", "ONT1", true); err == nil {
				t.Fatal("an unknown kind was stored")
			}
			if err := insert("A5", "reviews_waiting", "ONT1", true); err != nil {
				t.Fatalf("an earlier kind: %v", err)
			}
			if err := insert("A6", "manual", nil, false); err != nil {
				t.Fatalf("a manual automation: %v", err)
			}

			count := func(query string, args ...any) int {
				var n int
				if err := db.QueryRow(query, args...).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			tables := func() int {
				return count(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()
AND table_name IN (`+strings.TrimSuffix(strings.Repeat("?,", len(foundryFindingsTables)), ",")+`)`, anyStrings(foundryFindingsTables)...)
			}
			if got := tables(); got != len(foundryFindingsTables) {
				t.Fatalf("%d of %d tables after the Up", got, len(foundryFindingsTables))
			}
			if vitess {
				for _, table := range []string{"foundry_load_jobs", "foundry_automations"} {
					vitessChecks(t, db, table)
				}
			}
			if err := goose.DownTo(db, ".", foundryFindings-1); err != nil {
				t.Fatalf("down: %v", err)
			}
			if got := tables(); got != 0 {
				t.Fatalf("%d tables left after the Down", got)
			}
			if got := count(`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE()
AND table_name = 'foundry_load_jobs' AND column_name = 'unchecked_types'`); got != 0 {
				t.Fatal("unchecked_types is still on foundry_load_jobs after the Down")
			}
			if got := count(`SELECT COUNT(*) FROM information_schema.table_constraints WHERE constraint_schema = DATABASE()
AND table_name = 'foundry_load_jobs' AND constraint_name LIKE 'foundry_load_jobs_unchecked%'`); got != 0 {
				t.Fatal("unchecked_types' CHECK is still on foundry_load_jobs after the Down")
			}
			if err := goose.UpTo(db, ".", foundryFindings); err != nil {
				t.Fatalf("up again: %v", err)
			}
			if got := tables(); got != len(foundryFindingsTables) {
				t.Fatalf("%d of %d tables after the second Up", got, len(foundryFindingsTables))
			}
			for _, prefix := range []string{"foundry_automations_trigger_ch", "foundry_automations_cursor_ch"} {
				if got := automationKindChecks(t, db, prefix); len(got) != 1 {
					t.Fatalf("checks %v of %s after the round trip, want one", got, prefix)
				}
			}
		})
	}
}

func anyStrings(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}
