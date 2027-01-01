package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	foundryconfig "github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

const siteToken = "site-token-0123456789abcdefghijklmnop"

// secrets are the variables the local compose file passes.
func secrets(t *testing.T) {
	t.Setenv("HELIX_DB_DSN", "helix:pw@tcp(mysql:3306)/helix?parseTime=true&multiStatements=true")
	t.Setenv("HELIX_LOCAL__SITE_TOKEN", siteToken)
	t.Setenv("HELIX_LOCAL__S3__ENDPOINT", "http://localhost:8333")
	t.Setenv("HELIX_LOCAL__S3__ACCESS_KEY_ID", "foundry")
	t.Setenv("HELIX_LOCAL__S3__SECRET_ACCESS_KEY", "s3-secret")
	t.Setenv("HELIX_FOUNDRY__CONNECTORS__CURRENT_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
}

// agentTurns is the local ontology agent's --max-concurrent-turns, as
// local/compose.yaml runs it when local/.env leaves FOUNDRY_AGENT_TURNS
// unset.
func agentTurns(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile("../../../local/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == "- --max-concurrent-turns" })
	if i < 0 || i+1 == len(lines) {
		t.Fatal("local/compose.yaml runs the agent without --max-concurrent-turns")
	}
	value := strings.Trim(strings.TrimPrefix(strings.TrimSpace(lines[i+1]), "- "), `"`)
	if _, fallback, ok := strings.Cut(value, ":-"); ok {
		value = strings.TrimSuffix(fallback, "}")
	}
	turns, err := strconv.Atoi(value)
	if err != nil {
		t.Fatalf("--max-concurrent-turns %q: %v", lines[i+1], err)
	}
	return turns
}

// The image's file, with the compose file's store and secrets, is an install's
// configuration.
func TestBakedConfig(t *testing.T) {
	secrets(t)
	// The image names no store, so the compose file must name the one it runs.
	compose, err := os.ReadFile("../../../local/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"HELIX_LOCAL__S3__ENDPOINT: http://localhost:8333", "HELIX_LOCAL__S3__ACCESS_KEY_ID: foundry"} {
		if !strings.Contains(string(compose), line) {
			t.Fatalf("local/compose.yaml lacks %q", line)
		}
	}
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	l := cfg.Local
	if l.SiteToken != siteToken || l.HelixURL != "http://helix:8080" || l.S3.Endpoint != "http://localhost:8333" ||
		l.S3.AccessKeyID != "foundry" || l.S3.SecretAccessKey != "s3-secret" {
		t.Fatalf("local = %+v", l)
	}
	if l.Listen != (ListenConfig{REST: ":8081", GRPC: "127.0.0.1:50061", Health: "127.0.0.1:8083"}) {
		t.Fatalf("listen = %+v", l.Listen)
	}
	if cfg.DB.DSN != "helix:pw@tcp(mysql:3306)/helix?parseTime=true&multiStatements=true" || cfg.AWS.Region != "us-east-1" {
		t.Fatalf("db %q, region %q", cfg.DB.DSN, cfg.AWS.Region)
	}
	if cfg.Log != (LogConfig{Format: "json", Level: "info"}) {
		t.Fatalf("log = %+v", cfg.Log)
	}
	if f := cfg.foundry(); !f.Host.Local || f.Host.GatewayKey != "" {
		t.Fatalf("host = %+v", f.Host)
	}
	// Slack reaches the install through Helix's own relay, and its bot's
	// links open on this machine's site.
	if l.Relay != (RelayConfig{URL: helixDoor, SiteURL: helixSite}) {
		t.Fatalf("relay = %+v", l.Relay)
	}
	// Two drafts and three loads at once leave the agent two turns more,
	// for a revision and an enrichment measure: the agent refuses a call
	// past its turns. The install's one workspace may use every slot.
	f := cfg.foundry().Foundry
	if o, g, turns := f.Ontology, f.Graph, agentTurns(t); o.Concurrency != 2 || g.Concurrency != 3 || turns != 8 ||
		o.MaxRunningPerWorkspace != o.Concurrency || g.MaxRunningPerWorkspace != g.Concurrency ||
		turns < o.Concurrency+g.Concurrency+2 {
		t.Fatalf("foundry.ontology.concurrency %d (%d a workspace) and foundry.graph.concurrency %d (%d a workspace) with the agent's %d turns",
			o.Concurrency, o.MaxRunningPerWorkspace, g.Concurrency, g.MaxRunningPerWorkspace, turns)
	}
	if s := cfg.foundry().Foundry.Slack; !s.Enabled || s.SiteURL != l.SiteOrigin || s.HTTP.Listen != "127.0.0.1:8104" || s.ReadsHistory() {
		t.Fatalf("foundry.slack = %+v", s)
	}
}

// A development stamp's relay is allowed by name, over http too.
func TestACustomRelay(t *testing.T) {
	secrets(t)
	t.Setenv("HELIX_LOCAL__RELAY__URL", "http://127.0.0.1:8090")
	t.Setenv("HELIX_LOCAL__RELAY__SITE_URL", "https://dev.foundry.helix-db.com")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), "allow_custom_host") {
		t.Fatalf("err = %v", err)
	}
	t.Setenv("HELIX_LOCAL__RELAY__ALLOW_CUSTOM_HOST", "true")
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Local.Relay.URL != "http://127.0.0.1:8090" {
		t.Fatalf("relay = %+v", cfg.Local.Relay)
	}
}

// The image's Foundry settings: one plan, sold to no one, with every
// connector and Max's sync rules; model providers of every kind, Ollama
// first, with no default until the install sets one; and the longer steps
// of a model server on this machine.
func TestBakedFoundryConfig(t *testing.T) {
	secrets(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := cfg.foundry()
	if f.Foundry.Ask.HTTP.Listen == f.Foundry.Read.HTTP.Listen {
		t.Fatalf("ask and read share %q", f.Foundry.Ask.HTTP.Listen)
	}
	if plans := f.Billing.Plans; len(plans) != 1 || plans[0].Code != "local" || plans[0].AutumnPlanID != "" ||
		plans[0].Sync.Every != 15*time.Minute || !slices.Contains(plans[0].Sync.Capture, "log") {
		t.Fatalf("plans = %+v", plans)
	}
	defaults := foundryconfig.Defaults()
	if got := f.Foundry.AI; !slices.Equal(got.Kinds, []string{"ollama", "anthropic", "openai", "azure_openai", "openai_compatible", "bedrock", "cohere"}) ||
		got.Default.Provider != "" || !got.AllowPrivateHosts || got.CallTimeout != 30*time.Minute ||
		got.Probe.Timeout != 15*time.Minute || got.Probe.Lease != 20*time.Minute ||
		got.Probe.PollInterval != defaults.Foundry.AI.Probe.PollInterval || got.Probe.MaxAttempts != 3 {
		t.Fatalf("foundry.ai = %+v", got)
	}
	// A question gets the most the agent allows, and a draft forty minutes,
	// its attempt keeping the margin above.
	if got := f.Foundry.Ask.MaxWallSecs; got != foundryconfig.AskWallSecsLimit-1 {
		t.Fatalf("foundry.ask.max_wall_secs = %d", got)
	}
	// Its reads may each take 150 s and 1,000,000 matches, past the agent's
	// own caps, and no Helix request of one ends first.
	if a := f.Foundry.Ask; a.ReadWallMS != 150_000 || a.ReadScanEntities != 1_000_000 || a.HelixTimeoutSecs*1000 < a.ReadWallMS ||
		a.ReadWallMS <= defaults.Foundry.Ask.ReadWallMS || a.ReadScanEntities <= defaults.Foundry.Ask.ReadScanEntities ||
		a.Lease != 5*time.Minute {
		t.Fatalf("foundry.ask read_wall_ms %d, read_scan_entities %d, helix_timeout_secs %d, lease %s", a.ReadWallMS, a.ReadScanEntities, a.HelixTimeoutSecs, a.Lease)
	}
	// Three loads and three syncs at once, all of them of the one workspace
	// if need be; loads read 12 documents at once, and loads and drafts
	// unpack up to 100 GiB, keeping 4 GiB of what none uses.
	const workBytes, keepBytes = 100 << 30, 4 << 30
	if g := f.Foundry.Graph; g.Concurrency != 3 || g.DocumentsInFlight != 12 || g.Agent.MaxWorkBytes != workBytes ||
		g.Agent.CacheKeepBytes != keepBytes {
		t.Fatalf("foundry.graph = %+v", g)
	}
	if o := f.Foundry.Ontology; o.Agent.MaxWorkBytes != workBytes || o.Agent.CacheKeepBytes != keepBytes {
		t.Fatalf("foundry.ontology.agent max_work_bytes %d, cache_keep_bytes %d", o.Agent.MaxWorkBytes, o.Agent.CacheKeepBytes)
	}
	if s := f.Foundry.Sync; s.Concurrency != 3 || s.MaxRunningPerWorkspace != 3 || s.MaxRowsPerTable != 100_000_000 ||
		s.MaxTableBytes != foundryconfig.MaxSnapshotBytes {
		t.Fatalf("foundry.sync concurrency %d, max_running_per_workspace %d, max_rows_per_table %d, max_table_bytes %d",
			s.Concurrency, s.MaxRunningPerWorkspace, s.MaxRowsPerTable, s.MaxTableBytes)
	}
	if o := f.Foundry.Ontology; o.Agent.Limits.MaxWallSecs != 2400 || o.Timeout != 40*time.Minute+foundryconfig.AgentAttemptMargin {
		t.Fatalf("foundry.ontology timeout %s, agent.limits %+v", o.Timeout, o.Agent.Limits)
	}
}

// uncapped is every cap that may be none, by its key: those
// foundryconfig's validateCaps lets an install set to -1, events' aside,
// which no install serves.
func uncapped(f foundryconfig.Foundry) map[string]float64 {
	return map[string]float64{
		"ai.probe.per_hour":                      float64(f.AI.Probe.PerHour),
		"agent.monthly_usd":                      f.Agent.MonthlyUSD,
		"agent.per_hour":                         float64(f.Agent.PerHour),
		"ask.grantee_monthly_usd":                f.Ask.GranteeMonthlyUSD,
		"ask.grantee_per_hour":                   float64(f.Ask.GranteePerHour),
		"ask.monthly_usd":                        f.Ask.MonthlyUSD,
		"ask.per_hour":                           float64(f.Ask.PerHour),
		"automations.max_per_workspace":          float64(f.Automations.MaxPerWorkspace),
		"automations.monthly_usd":                f.Automations.MonthlyUSD,
		"automations.runs_per_day":               float64(f.Automations.RunsPerDay),
		"documents.deep_read.monthly_usd":        f.Documents.DeepRead.MonthlyUSD,
		"documents.max_per_workspace":            float64(f.Documents.MaxPerWorkspace),
		"graph.monthly_usd":                      f.Graph.MonthlyUSD,
		"onboarding.research.monthly_usd":        f.Onboarding.Research.MonthlyUSD,
		"onboarding.research.per_user_per_hour":  float64(f.Onboarding.Research.PerUserPerHour),
		"ontology.max_document_sets":             float64(f.Ontology.MaxDocumentSets),
		"ontology.max_tables":                    float64(f.Ontology.MaxTables),
		"ontology.per_hour":                      float64(f.Ontology.PerHour),
		"ontology.plan_advice.monthly_usd":       f.Ontology.PlanAdvice.MonthlyUSD,
		"ontology.plan_advice.per_user_per_hour": float64(f.Ontology.PlanAdvice.PerUserPerHour),
		"reviews.advise.monthly_usd":             f.Reviews.Advise.MonthlyUSD,
		"workflows.assess.monthly_usd":           f.Workflows.Assess.MonthlyUSD,
	}
}

// An install has no usage limits: every cap that may be none is, and the
// same settings are refused where Foundry is hosted.
func TestAnInstallHasNoUsageLimits(t *testing.T) {
	secrets(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := cfg.foundry()
	for key, value := range uncapped(f.Foundry) {
		if value != float64(model.NoCap) {
			t.Errorf("foundry.%s = %v, a limit", key, value)
		}
	}
	roles := foundryconfig.Roles{API: true}
	if err := f.Validate(roles); err != nil {
		t.Fatal(err)
	}
	f.Host.Local = false
	if err := f.Validate(roles); err == nil || !strings.Contains(err.Error(), "which only a self-hosted install may set") {
		t.Fatalf("the same settings hosted = %v", err)
	}
}

// What one run may spend and take, and how large a file may be, stay
// bounded, generously: no run goes on without end. A document's text is
// what a load can write in one piece.
func TestBakedRunLimits(t *testing.T) {
	secrets(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := cfg.Foundry
	if f.Graph.MaxJobUSD != 100 || f.Ontology.Agent.Limits != (foundryconfig.AgentLimits{MaxUSD: 30, MaxSteps: 400, MaxWallSecs: 2400}) {
		t.Errorf("a load $%v, a draft %+v", f.Graph.MaxJobUSD, f.Ontology.Agent.Limits)
	}
	if a := f.Ask; a.MaxUSD != 2 || a.MaxSteps != 40 || a.MaxReads != 24 || a.MaxRunning != 4 || a.MaxRunning > a.Concurrency {
		t.Errorf("a question: $%v, %d steps, %d reads, %d of %d at once", a.MaxUSD, a.MaxSteps, a.MaxReads, a.MaxRunning, a.Concurrency)
	}
	if a := f.Agent; a.MaxUSD != 2 || a.MaxSteps != 40 || a.MaxWallSecs != 600 || a.MaxRunning != 4 {
		t.Errorf("a turn: $%v, %d steps, %d s, %d at once", a.MaxUSD, a.MaxSteps, a.MaxWallSecs, a.MaxRunning)
	}
	if a := f.Automations; a.MaxUSD != 2 || a.MaxRunning != 4 {
		t.Errorf("an agent's step: $%v, %d at once", a.MaxUSD, a.MaxRunning)
	}
	if n := f.Reviews.Advise.MaxPerLoad; n != 2000 {
		t.Errorf("review advice: %d a load", n)
	}
	if d := f.Documents; d.MaxBytes != 1<<20 || d.MaxTableBytes != 3<<20 || d.MaxPDFBytes != 3<<20 || d.Worker.MaxPages != 1000 || d.DeepRead.Timeout != 2*time.Hour {
		t.Errorf("a text %d, a table %d, a PDF %d bytes and %d pages, deep read in %s", d.MaxBytes, d.MaxTableBytes, d.MaxPDFBytes, d.Worker.MaxPages, d.DeepRead.Timeout)
	}
	if s := f.Sync; s.MaxSourceBytes != 4<<30 || s.MaxConnectorBytes != 100<<30 {
		t.Errorf("a source %d, a connector %d bytes", s.MaxSourceBytes, s.MaxConnectorBytes)
	}
}

// An owner may cap a month on their own key, however small, and one run,
// however large: the install starts, holds the month, and one run spends at
// most the whole of it. A month of 0 spends nothing. No month caps another's.
func TestAnOwnersMonth(t *testing.T) {
	type spend struct{ month, run float64 }
	read := func(t *testing.T) map[string]spend {
		t.Helper()
		secrets(t)
		cfg, err := load("foundry.yaml")
		if err != nil {
			t.Fatal(err)
		}
		f := cfg.Foundry
		return map[string]spend{
			"GRAPH":           {f.Graph.MonthlyUSD, f.Graph.MaxJobUSD},
			"ASK":             {f.Ask.MonthlyUSD, f.Ask.MaxUSD},
			"AGENT":           {f.Agent.MonthlyUSD, f.Agent.MaxUSD},
			"AUTOMATIONS":     {f.Automations.MonthlyUSD, f.Automations.MaxUSD},
			"REVIEWS__ADVISE": {f.Reviews.Advise.MonthlyUSD, 0},
		}
	}
	none := map[string]spend{"GRAPH": {-1, 100}, "ASK": {-1, 2}, "AGENT": {-1, 2}, "AUTOMATIONS": {-1, 2}, "REVIEWS__ADVISE": {-1, 0}}
	for name, tc := range map[string]struct {
		env  map[string]string
		want map[string]spend
	}{
		"none":                       {nil, nil},
		"left blank":                 {map[string]string{"GRAPH__MONTHLY_USD": "", "ASK__MONTHLY_USD": "", "AGENT__MONTHLY_USD": "", "AUTOMATIONS__MONTHLY_USD": "", "REVIEWS__ADVISE__MONTHLY_USD": ""}, nil},
		"loads, as the run's cap":    {map[string]string{"GRAPH__MONTHLY_USD": "100"}, map[string]spend{"GRAPH": {100, 100}}},
		"loads, under the run's cap": {map[string]string{"GRAPH__MONTHLY_USD": "15"}, map[string]spend{"GRAPH": {15, 15}}},
		"loads, far above it":        {map[string]string{"GRAPH__MONTHLY_USD": "2000"}, map[string]spend{"GRAPH": {2000, 100}}},
		"loads, and a load":          {map[string]string{"GRAPH__MONTHLY_USD": "50", "GRAPH__MAX_JOB_USD": "40"}, map[string]spend{"GRAPH": {50, 40}}},
		"loads, and a load past it":  {map[string]string{"GRAPH__MONTHLY_USD": "30", "GRAPH__MAX_JOB_USD": "40"}, map[string]spend{"GRAPH": {30, 30}}},
		"loads, a load left blank":   {map[string]string{"GRAPH__MONTHLY_USD": "50", "GRAPH__MAX_JOB_USD": ""}, map[string]spend{"GRAPH": {50, 50}}},
		"questions":                  {map[string]string{"ASK__MONTHLY_USD": "1", "ASK__MAX_USD": "2"}, map[string]spend{"ASK": {1, 1}}},
		"questions, amply":           {map[string]string{"ASK__MONTHLY_USD": "30"}, map[string]spend{"ASK": {30, 2}}},
		"the Assistant":              {map[string]string{"AGENT__MONTHLY_USD": "5", "AGENT__MAX_USD": "7"}, map[string]spend{"AGENT": {5, 5}}},
		"workflows":                  {map[string]string{"AUTOMATIONS__MONTHLY_USD": "1.5"}, map[string]spend{"AUTOMATIONS": {1.5, 1.5}}},
		"review advice":              {map[string]string{"REVIEWS__ADVISE__MONTHLY_USD": "2.5"}, map[string]spend{"REVIEWS__ADVISE": {2.5, 0}}},
		"no limit, said":             {map[string]string{"GRAPH__MONTHLY_USD": "-1"}, nil},
		"nothing": {map[string]string{"GRAPH__MONTHLY_USD": "0", "ASK__MONTHLY_USD": "0", "AGENT__MONTHLY_USD": "0", "AUTOMATIONS__MONTHLY_USD": "0", "REVIEWS__ADVISE__MONTHLY_USD": "0"},
			map[string]spend{"GRAPH": {0, 100}, "ASK": {0, 2}, "AGENT": {0, 2}, "AUTOMATIONS": {0, 2}, "REVIEWS__ADVISE": {0, 0}}},
	} {
		t.Run(name, func(t *testing.T) {
			for key, value := range tc.env {
				t.Setenv("HELIX_FOUNDRY__"+key, value)
			}
			want := maps.Clone(none)
			maps.Copy(want, tc.want)
			if got := read(t); !maps.Equal(got, want) {
				t.Fatalf("months and runs = %v, want %v", got, want)
			}
		})
	}
	// What is no amount is refused, naming the variable the owner set.
	for variable, set := range map[string][2]string{
		"FOUNDRY_MONTHLY_USD":               {"GRAPH__MONTHLY_USD", "-5"},
		"FOUNDRY_ASK_MONTHLY_USD":           {"ASK__MONTHLY_USD", "$20"},
		"FOUNDRY_ASSISTANT_MONTHLY_USD":     {"AGENT__MONTHLY_USD", "NaN"},
		"FOUNDRY_WORKFLOWS_MONTHLY_USD":     {"AUTOMATIONS__MONTHLY_USD", "Inf"},
		"FOUNDRY_REVIEW_ADVICE_MONTHLY_USD": {"REVIEWS__ADVISE__MONTHLY_USD", "none"},
		"FOUNDRY_LOAD_MAX_USD":              {"GRAPH__MAX_JOB_USD", "0"},
		"FOUNDRY_DRAFT_MAX_USD":             {"ONTOLOGY__AGENT__LIMITS__MAX_USD", "-1"},
		"FOUNDRY_DRAFT_MAX_STEPS":           {"ONTOLOGY__AGENT__LIMITS__MAX_STEPS", "0"},
		"FOUNDRY_DRAFT_MAX_SECS":            {"ONTOLOGY__AGENT__LIMITS__MAX_WALL_SECS", "40m"},
		"FOUNDRY_ASK_MAX_USD":               {"ASK__MAX_USD", "0"},
		"FOUNDRY_ASK_MAX_STEPS":             {"ASK__MAX_STEPS", "0"},
		"FOUNDRY_ASK_MAX_READS":             {"ASK__MAX_READS", "0"},
		"FOUNDRY_ASSISTANT_MAX_USD":         {"AGENT__MAX_USD", "0"},
		"FOUNDRY_ASSISTANT_MAX_STEPS":       {"AGENT__MAX_STEPS", "0"},
		"FOUNDRY_ASSISTANT_MAX_SECS":        {"AGENT__MAX_WALL_SECS", "NaN"},
		"FOUNDRY_WORKFLOWS_MAX_USD":         {"AUTOMATIONS__MAX_USD", "0"},
	} {
		t.Run(variable+" as "+set[1], func(t *testing.T) {
			secrets(t)
			t.Setenv("HELIX_FOUNDRY__"+set[0], set[1])
			if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), variable+" (") {
				t.Fatalf("load = %v", err)
			}
		})
	}
}

// A draft its owner gives longer gets its attempt longer too; one given less
// keeps the image's attempt.
func TestADraftsTime(t *testing.T) {
	for secs, want := range map[string]time.Duration{
		"7200": 2*time.Hour + foundryconfig.AgentAttemptMargin, "600": 45 * time.Minute, "": 45 * time.Minute,
	} {
		t.Run(secs, func(t *testing.T) {
			secrets(t)
			t.Setenv("HELIX_FOUNDRY__ONTOLOGY__AGENT__LIMITS__MAX_WALL_SECS", secs)
			cfg, err := load("foundry.yaml")
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Foundry.Ontology.Timeout; got != want {
				t.Fatalf("foundry.ontology.timeout = %s, want %s", got, want)
			}
		})
	}
}

// An install raises or lowers its questions' read caps with HELIX_
// variables, as local/README.md says; one past the question's own wall time
// stops the install before it starts.
func TestAskReadCapsFromEnvironment(t *testing.T) {
	secrets(t)
	t.Setenv("HELIX_FOUNDRY__ASK__READ_WALL_MS", "60000")
	t.Setenv("HELIX_FOUNDRY__ASK__READ_SCAN_ENTITIES", "200000")
	t.Setenv("HELIX_FOUNDRY__ASK__HELIX_TIMEOUT_SECS", "60")
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if a := cfg.Foundry.Ask; a.ReadWallMS != 60_000 || a.ReadScanEntities != 200_000 || a.HelixTimeoutSecs != 60 {
		t.Fatalf("foundry.ask read_wall_ms %d, read_scan_entities %d, helix_timeout_secs %d", a.ReadWallMS, a.ReadScanEntities, a.HelixTimeoutSecs)
	}
	t.Setenv("HELIX_FOUNDRY__ASK__READ_WALL_MS", "300000")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), "foundry.ask.read_wall_ms (300000) must be at most max_wall_secs (299s)") {
		t.Fatalf("load = %v", err)
	}
}

// An install sets spend caps and how much runs at once in local/.env,
// which local/compose.yaml passes to foundry as these variables.
func TestLimitsFromEnvironment(t *testing.T) {
	secrets(t)
	for key, value := range map[string]string{
		"GRAPH__MAX_JOB_USD": "5", "GRAPH__MONTHLY_USD": "50", "ONTOLOGY__AGENT__LIMITS__MAX_USD": "3",
		"ONTOLOGY__AGENT__LIMITS__MAX_STEPS": "50", "AGENT__MAX_USD": "4", "AGENT__MAX_STEPS": "60", "AGENT__MAX_WALL_SECS": "900", "AUTOMATIONS__MAX_USD": "6",
		"ASK__MAX_USD": "0.25", "ASK__MONTHLY_USD": "15", "AGENT__MONTHLY_USD": "12", "AUTOMATIONS__MONTHLY_USD": "9",
		"GRAPH__CONCURRENCY": "2", "GRAPH__MAX_RUNNING_PER_WORKSPACE": "1", "GRAPH__DOCUMENTS_IN_FLIGHT": "6", "GRAPH__AGENT__MAX_WORK_BYTES": "1073741824",
		"ONTOLOGY__AGENT__MAX_WORK_BYTES": "2147483648", "GRAPH__AGENT__CACHE_KEEP_BYTES": "536870912",
		"ONTOLOGY__AGENT__CACHE_KEEP_BYTES": "268435456", "SYNC__CONCURRENCY": "4", "SYNC__MAX_RUNNING_PER_WORKSPACE": "2",
		"SYNC__MAX_ROWS_PER_TABLE": "5000000", "SYNC__MAX_TABLE_BYTES": "1073741824",
	} {
		t.Setenv("HELIX_FOUNDRY__"+key, value)
	}
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := cfg.Foundry
	if g := f.Graph; g.MaxJobUSD != 5 || g.MonthlyUSD != 50 || g.Concurrency != 2 || g.MaxRunningPerWorkspace != 1 || g.DocumentsInFlight != 6 || g.Agent.MaxWorkBytes != 1<<30 ||
		g.Agent.CacheKeepBytes != 512<<20 {
		t.Fatalf("foundry.graph = %+v", g)
	}
	if o := f.Ontology.Agent; o.Limits.MaxUSD != 3 || o.Limits.MaxSteps != 50 || o.MaxWorkBytes != 2<<30 || o.CacheKeepBytes != 256<<20 {
		t.Fatalf("foundry.ontology.agent = %+v", o)
	}
	if a := f.Ask; a.MaxUSD != 0.25 || a.MonthlyUSD != 15 || f.Agent.MonthlyUSD != 12 || f.Automations.MonthlyUSD != 9 {
		t.Fatalf("foundry.ask max_usd %v, monthly_usd %v; agent %v; automations %v", a.MaxUSD, a.MonthlyUSD, f.Agent.MonthlyUSD, f.Automations.MonthlyUSD)
	}
	// A turn given longer has a Slack message behind it wait longer too.
	if a := f.Agent; a.MaxUSD != 4 || a.MaxSteps != 60 || a.MaxWallSecs != 900 || f.Automations.MaxUSD != 6 || f.Slack.BusyWait != 16*time.Minute {
		t.Fatalf("a turn $%v, %d steps, %d s, and Slack waits %s; an agent's step $%v", a.MaxUSD, a.MaxSteps, a.MaxWallSecs, f.Slack.BusyWait, f.Automations.MaxUSD)
	}
	if s := f.Sync; s.Concurrency != 4 || s.MaxRunningPerWorkspace != 2 || s.MaxRowsPerTable != 5_000_000 || s.MaxTableBytes != 1<<30 {
		t.Fatalf("foundry.sync = %+v", s)
	}
}

// An owner may set a cap Foundry leaves out, or say there is none with -1, a
// count's and a month's alike: only what may have none, and nothing else
// below zero.
func TestNoCapFromEnvironment(t *testing.T) {
	secrets(t)
	t.Setenv("HELIX_FOUNDRY__ASK__PER_HOUR", "200")
	t.Setenv("HELIX_FOUNDRY__DOCUMENTS__MAX_PER_WORKSPACE", "2000")
	capped, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if f := capped.Foundry; f.Ask.PerHour != 200 || f.Documents.MaxPerWorkspace != 2000 {
		t.Fatalf("caps an owner set: %v questions an hour, %v documents", f.Ask.PerHour, f.Documents.MaxPerWorkspace)
	}
	t.Setenv("HELIX_FOUNDRY__ASK__PER_HOUR", "-1")
	t.Setenv("HELIX_FOUNDRY__ASK__MONTHLY_USD", "-1")
	t.Setenv("HELIX_FOUNDRY__GRAPH__MONTHLY_USD", "-1")
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if f := cfg.Foundry; f.Ask.PerHour != model.NoCap || f.Ask.MonthlyMicros() != model.NoCap || f.Graph.MonthBudget(time.Now()).CapFor(nil) != model.NoCap {
		t.Fatalf("foundry.ask per_hour %v, monthly_usd %v; foundry.graph monthly_usd %v", f.Ask.PerHour, f.Ask.MonthlyUSD, f.Graph.MonthlyUSD)
	}
	t.Setenv("HELIX_FOUNDRY__ASK__MAX_RUNNING", "-1")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), "max_running") {
		t.Fatalf("-1 at once = %v", err)
	}
}

// An install gives each Helix request of a load longer in local/.env, which
// local/compose.yaml passes to foundry as these variables; a lease or a
// backoff under twice the timeout stops it before it starts, naming the
// variable to raise.
func TestGraphTimeoutFromEnvironment(t *testing.T) {
	secrets(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defaults := foundryconfig.Defaults().Foundry.Graph
	if g := cfg.foundry().Foundry.Graph; g.HelixTimeoutSecs != defaults.HelixTimeoutSecs || g.Lease != defaults.Lease || g.RetryBackoff != defaults.RetryBackoff {
		t.Fatalf("foundry.graph helix_timeout_secs %d, lease %s, retry_backoff %s", g.HelixTimeoutSecs, g.Lease, g.RetryBackoff)
	}
	t.Setenv("HELIX_FOUNDRY__GRAPH__HELIX_TIMEOUT_SECS", "180")
	t.Setenv("HELIX_FOUNDRY__GRAPH__LEASE", "6m")
	t.Setenv("HELIX_FOUNDRY__GRAPH__RETRY_BACKOFF", "6m")
	if cfg, err = load("foundry.yaml"); err != nil {
		t.Fatal(err)
	}
	if g := cfg.foundry().Foundry.Graph; g.HelixTimeoutSecs != 180 || g.Lease != 6*time.Minute || g.RetryBackoff != 6*time.Minute {
		t.Fatalf("foundry.graph helix_timeout_secs %d, lease %s, retry_backoff %s", g.HelixTimeoutSecs, g.Lease, g.RetryBackoff)
	}
	t.Setenv("HELIX_FOUNDRY__GRAPH__LEASE", "2m")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(),
		"foundry.graph.lease (FOUNDRY_GRAPH_LEASE) is 2m0s, under twice helix_timeout_secs (FOUNDRY_GRAPH_HELIX_TIMEOUT_SECS) (180s): raise the lease to at least 6m0s") {
		t.Fatalf("load = %v", err)
	}
	t.Setenv("HELIX_FOUNDRY__GRAPH__LEASE", "6m")
	t.Setenv("HELIX_FOUNDRY__GRAPH__RETRY_BACKOFF", "5m")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(),
		"foundry.graph.retry_backoff (FOUNDRY_GRAPH_RETRY_BACKOFF) is 5m0s, under twice helix_timeout_secs (FOUNDRY_GRAPH_HELIX_TIMEOUT_SECS) (180s): raise the backoff to at least 6m0s") {
		t.Fatalf("load = %v", err)
	}
	// Raising the timeout alone names both values to raise at once.
	t.Setenv("HELIX_FOUNDRY__GRAPH__LEASE", "")
	t.Setenv("HELIX_FOUNDRY__GRAPH__RETRY_BACKOFF", "")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(),
		"foundry.graph.lease (FOUNDRY_GRAPH_LEASE) is 2m0s and foundry.graph.retry_backoff (FOUNDRY_GRAPH_RETRY_BACKOFF) is 2m0s, "+
			"under twice helix_timeout_secs (FOUNDRY_GRAPH_HELIX_TIMEOUT_SECS) (180s): raise the lease and the backoff to at least 6m0s") {
		t.Fatalf("load = %v", err)
	}
}

// An install keeps its audit log for ever unless its .env says otherwise,
// and a retention Foundry refuses stops it before it starts.
func TestAuditRetentionFromEnvironment(t *testing.T) {
	secrets(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.foundry().Foundry.Audit.Retention; got != 0 {
		t.Fatalf("foundry.audit.retention = %s, want 0 (for ever)", got)
	}
	t.Setenv("HELIX_FOUNDRY__AUDIT__RETENTION", "2160h")
	if cfg, err = load("foundry.yaml"); err != nil {
		t.Fatal(err)
	}
	if got := cfg.foundry().Foundry.Audit.Retention; got != 2160*time.Hour {
		t.Fatalf("foundry.audit.retention = %s, want 2160h", got)
	}
	t.Setenv("HELIX_FOUNDRY__AUDIT__RETENTION", "24h")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), "foundry.audit.retention") {
		t.Fatalf("a day's retention: err = %v", err)
	}
}

// An install sets a question's reads and steps with HELIX_ variables; an
// empty one (an override left blank) keeps foundry.yaml's value, and a cap
// of 0 stops the install before it starts.
func TestAskCapsFromEnvironment(t *testing.T) {
	secrets(t)
	for _, k := range []string{"MAX_READS", "MAX_STEPS", "READ_SCAN_ENTITIES"} {
		t.Setenv("HELIX_FOUNDRY__ASK__"+k, "")
	}
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if a := cfg.Foundry.Ask; a.MaxReads != 24 || a.MaxSteps != 40 || a.ReadScanEntities != 1_000_000 {
		t.Fatalf("foundry.ask max_reads %d, max_steps %d, read_scan_entities %d", a.MaxReads, a.MaxSteps, a.ReadScanEntities)
	}
	t.Setenv("HELIX_FOUNDRY__ASK__MAX_READS", "30")
	t.Setenv("HELIX_FOUNDRY__ASK__MAX_STEPS", "50")
	t.Setenv("HELIX_FOUNDRY__ASK__READ_SCAN_ENTITIES", "500000")
	if cfg, err = load("foundry.yaml"); err != nil {
		t.Fatal(err)
	}
	if a := cfg.Foundry.Ask; a.MaxReads != 30 || a.MaxSteps != 50 || a.ReadScanEntities != 500_000 {
		t.Fatalf("foundry.ask max_reads %d, max_steps %d, read_scan_entities %d", a.MaxReads, a.MaxSteps, a.ReadScanEntities)
	}
	t.Setenv("HELIX_FOUNDRY__ASK__MAX_READS", "0")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), "FOUNDRY_ASK_MAX_READS (foundry.ask.max_reads)") {
		t.Fatalf("load = %v", err)
	}
}

// Splitting an ontology into subgraphs is off unless the install turns it
// on with its variable.
func TestSplitSubgraphsFromEnvironment(t *testing.T) {
	secrets(t)
	cfg, err := load("foundry.yaml")
	if err != nil || cfg.Foundry.Ontology.SplitSubgraphs {
		t.Fatalf("foundry.ontology.split_subgraphs %v, %v", cfg.Foundry.Ontology.SplitSubgraphs, err)
	}
	t.Setenv("HELIX_FOUNDRY__ONTOLOGY__SPLIT_SUBGRAPHS", "true")
	if cfg, err = load("foundry.yaml"); err != nil || !cfg.Foundry.Ontology.SplitSubgraphs {
		t.Fatalf("foundry.ontology.split_subgraphs %v, %v", cfg.Foundry.Ontology.SplitSubgraphs, err)
	}
}

// An install's own default model provider comes from the compose file's
// FOUNDRY_AI_* variables, any of them empty when unset; the ai package
// checks it as the process starts.
func TestAIDefaultFromEnvironment(t *testing.T) {
	const bedrock = "us.anthropic.claude-sonnet-5-5"
	for name, tc := range map[string]struct {
		env  map[string]string
		want foundryconfig.AIDefault
	}{
		"Amazon Bedrock": {map[string]string{
			"PROVIDER": "bedrock", "REGION": "eu-west-1", "API_KEY": "ABSKbG9jYWwtYmVkcm9jay1rZXk=",
			"MODELS__DRAFT": bedrock, "MODELS__ASK": bedrock, "MODELS__EXTRACT": bedrock, "MODELS__VERIFY": bedrock,
		}, foundryconfig.AIDefault{Provider: "bedrock", Region: "eu-west-1", APIKey: "ABSKbG9jYWwtYmVkcm9jay1rZXk=",
			Models: foundryconfig.AIModels{Draft: bedrock, Ask: bedrock, Extract: bedrock, Verify: bedrock}}},
		"Ollama, its window unset": {map[string]string{
			"PROVIDER": "ollama", "API_KEY": "", "BASE_URL": "http://127.0.0.1:11434", "CONTEXT_TOKENS": "",
			"MODELS__DRAFT": "qwen3:32b", "MODELS__ASK": "qwen3:8b", "MODELS__EXTRACT": "qwen3:8b", "MODELS__VERIFY": "qwen3:8b",
		}, foundryconfig.AIDefault{Provider: "ollama", BaseURL: "http://127.0.0.1:11434",
			Models: foundryconfig.AIModels{Draft: "qwen3:32b", Ask: "qwen3:8b", Extract: "qwen3:8b", Verify: "qwen3:8b"}}},
		"Ollama with a window": {map[string]string{
			"PROVIDER": "ollama", "BASE_URL": "http://127.0.0.1:11434", "CONTEXT_TOKENS": "65536",
			"MODELS__DRAFT": "qwen3:32b", "MODELS__ASK": "qwen3:8b", "MODELS__EXTRACT": "qwen3:8b", "MODELS__VERIFY": "qwen3:8b",
		}, foundryconfig.AIDefault{Provider: "ollama", BaseURL: "http://127.0.0.1:11434", ContextTokens: 65536,
			Models: foundryconfig.AIModels{Draft: "qwen3:32b", Ask: "qwen3:8b", Extract: "qwen3:8b", Verify: "qwen3:8b"}}},
		"a custom server with no key": {map[string]string{
			"PROVIDER": "openai_compatible", "BASE_URL": "http://host.docker.internal:1234/v1", "API": "responses",
			"MODELS__DRAFT": "qwen3-32b", "MODELS__ASK": "qwen3-32b", "MODELS__EXTRACT": "qwen3-8b", "MODELS__VERIFY": "qwen3-8b",
		}, foundryconfig.AIDefault{Provider: "openai_compatible", BaseURL: "http://host.docker.internal:1234/v1", API: "responses",
			Models: foundryconfig.AIModels{Draft: "qwen3-32b", Ask: "qwen3-32b", Extract: "qwen3-8b", Verify: "qwen3-8b"}}},
		"a custom server with a key": {map[string]string{
			"PROVIDER": "openai_compatible", "BASE_URL": "http://host.docker.internal:1234/v1", "API_KEY": "sk-local-gateway-0123456789",
			"MODELS__DRAFT": "qwen3-32b", "MODELS__ASK": "qwen3-32b", "MODELS__EXTRACT": "qwen3-8b", "MODELS__VERIFY": "qwen3-8b",
		}, foundryconfig.AIDefault{Provider: "openai_compatible", BaseURL: "http://host.docker.internal:1234/v1", APIKey: "sk-local-gateway-0123456789",
			Models: foundryconfig.AIModels{Draft: "qwen3-32b", Ask: "qwen3-32b", Extract: "qwen3-8b", Verify: "qwen3-8b"}}},
	} {
		t.Run(name, func(t *testing.T) {
			secrets(t)
			for k, v := range tc.env {
				t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__"+k, v)
			}
			cfg, err := load("foundry.yaml")
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Foundry.AI.Default; got != tc.want {
				t.Fatalf("foundry.ai.default = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Every key takes a HELIX_ variable: one underscore between segments, or
// two where a segment has its own.
func TestEnvironmentOverrides(t *testing.T) {
	secrets(t)
	t.Setenv("HELIX_LOCAL__HELIX_URL", "https://helix.example:8443/")
	t.Setenv("HELIX_LOCAL__LISTEN__REST", "127.0.0.1:9081")
	t.Setenv("HELIX_LOG_LEVEL", "debug")
	t.Setenv("HELIX_AWS_REGION", "eu-west-1")
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Local.HelixURL != "https://helix.example:8443/" || cfg.Local.Listen.REST != "127.0.0.1:9081" ||
		cfg.Log.Level != "debug" || cfg.AWS.Region != "eu-west-1" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// Without a file the defaults hold and the secrets are required.
func TestDefaults(t *testing.T) {
	t.Setenv("HELIX_DB_DSN", "")
	if _, err := load(""); err == nil || !strings.Contains(err.Error(), "db.dsn is required") {
		t.Fatalf("err = %v", err)
	}
	if _, err := load("no-such-file.yaml"); err == nil {
		t.Fatal("loaded a missing file")
	}
}

func TestValidate(t *testing.T) {
	secrets(t)
	valid := func() *Config {
		c, err := load("foundry.yaml")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if err := valid().validate(); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"no dsn":             {func(c *Config) { c.DB.DSN = " " }, "db.dsn is required"},
		"a short token":      {func(c *Config) { c.Local.SiteToken = siteToken[:31] }, "at least 32 bytes"},
		"no helix":           {func(c *Config) { c.Local.HelixURL = "" }, "local.helix_url must be an http(s) origin"},
		"a helix path":       {func(c *Config) { c.Local.HelixURL = "http://helix:8080/v2" }, "local.helix_url must be"},
		"a helix query":      {func(c *Config) { c.Local.HelixURL = "http://helix:8080?x=1" }, "local.helix_url must be"},
		"a helix user":       {func(c *Config) { c.Local.HelixURL = "http://u:p@helix:8080" }, "local.helix_url must be"},
		"a helix fragment":   {func(c *Config) { c.Local.HelixURL = "http://helix:8080#x" }, "local.helix_url must be"},
		"no site origin":     {func(c *Config) { c.Local.SiteOrigin = "" }, "local.site_origin must be"},
		"a site path":        {func(c *Config) { c.Local.SiteOrigin = "http://localhost:3000/app" }, "local.site_origin must be"},
		"another scheme":     {func(c *Config) { c.Local.HelixURL = "ftp://helix" }, "local.helix_url must be"},
		"no store":           {func(c *Config) { c.Local.S3.Endpoint = "localhost:8333" }, "local.s3.endpoint must be"},
		"no store key":       {func(c *Config) { c.Local.S3.AccessKeyID = "" }, "local.s3.access_key_id and"},
		"no store secret":    {func(c *Config) { c.Local.S3.SecretAccessKey = "" }, "local.s3.access_key_id and"},
		"no region":          {func(c *Config) { c.AWS.Region = "" }, "aws.region is required"},
		"no rest listener":   {func(c *Config) { c.Local.Listen.REST = "" }, "local.listen.rest is required"},
		"no grpc listener":   {func(c *Config) { c.Local.Listen.GRPC = "" }, "local.listen.grpc is required"},
		"no health listener": {func(c *Config) { c.Local.Listen.Health = "" }, "local.listen.health is required"},
		// Helix's relay is Helix's own, but where allowed.
		"another relay":      {func(c *Config) { c.Local.Relay.URL = "https://ingest.evil.example" }, "local.relay.url must be https://ingest.helix-db.com"},
		"another relay site": {func(c *Config) { c.Local.Relay.SiteURL = "https://dev.foundry.helix-db.com" }, "local.relay.site_url must be"},
		"a relay path": {func(c *Config) {
			c.Local.Relay.AllowCustomHost, c.Local.Relay.URL = true, "https://ingest.dev.helix-db.com/v1"
		}, "local.relay.url must be an http(s) origin"},
		"a relay of no scheme": {func(c *Config) { c.Local.Relay.SiteURL = "foundry.helix-db.com" }, "local.relay.site_url must be an http(s) origin"},
		"a Slack listener":     {func(c *Config) { c.Foundry.Slack.HTTP.Listen = "" }, "foundry.slack.http.listen"},
		// Foundry's own checks, for a host on one machine running every part
		// the install runs.
		"no data bucket":    {func(c *Config) { c.Foundry.Sync.DataBucket = "" }, "local mode needs foundry.sync.data_bucket"},
		"a plan sold":       {func(c *Config) { c.Billing.Autumn.Foundry.Plans[0].AutumnPlanID = "pro" }, "local mode sells no plan"},
		"no agent for read": {func(c *Config) { c.Foundry.Read.AgentAddr = "" }, "foundry.read.agent_addr must be set"},
		"an ask listener":   {func(c *Config) { c.Foundry.Ask.HTTP.Listen = "" }, "foundry.ask"},
		// A default configured and one found exclude each other.
		"a default and a look for one": {func(c *Config) {
			c.Foundry.AI.Default = foundryconfig.AIDefault{Provider: "anthropic", APIKey: "test",
				Models: foundryconfig.AIModels{Draft: "claude-opus-5-5", Ask: "claude-sonnet-5-5", Extract: "claude-haiku-5-5", Verify: "claude-sonnet-5-5"}}
		}, "a local install finds its default only when it sets none"},
	} {
		t.Run(name, func(t *testing.T) {
			c := valid()
			tc.change(c)
			if err := c.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// No provider configured is a look for one on this machine, shared by every
// part of the install; "none" is none at all, whatever else is set; a
// provider is that provider, and no look.
func TestAIDefaultDetection(t *testing.T) {
	secrets(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Every part's configuration holds the one the look stores into.
	if first, again := cfg.foundry(), cfg.foundry(); cfg.detectedAI == nil || first.Host.DetectedAI != cfg.detectedAI || again.Host.DetectedAI != cfg.detectedAI {
		t.Fatalf("detected = %v", cfg.detectedAI)
	}
	d, err := newDetector(cfg.foundry(), slog.New(slog.NewTextHandler(io.Discard, nil)), func(k string) string {
		return map[string]string{"ANTHROPIC_API_KEY": "sk-ant-x", "OPENAI_API_KEY": "sk-x"}[k]
	})
	if err != nil || d == nil || d.AnthropicKey != "sk-ant-x" || d.OpenAIKey != "sk-x" || d.Live != cfg.detectedAI || d.Check == nil {
		t.Fatalf("detector = %+v, %v", d, err)
	}
	// What it finds is checked as the configured default would be.
	if _, err := d.Check(foundryconfig.AIDefault{Provider: "ollama", BaseURL: "http://127.0.0.1:11434/v1", Models: foundryconfig.AIModels{
		Draft: "m", Ask: "m", Extract: "m", Verify: "m"}}, nil); err == nil {
		t.Fatal("checked an Ollama default at /v1")
	}

	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__PROVIDER", "none")
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__MODELS__DRAFT", "ignored")
	t.Setenv("HELIX_FOUNDRY__AI__EXTRA__OPENAI__API_KEY", "sk-ignored")
	cfg, err = load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.detectedAI != nil || cfg.Foundry.AI.Default != (foundryconfig.AIDefault{}) || cfg.Foundry.AI.Extra != nil {
		t.Fatalf("none: detected %v, default %+v", cfg.detectedAI, cfg.Foundry.AI.Default)
	}
	if d, err := newDetector(cfg.foundry(), slog.Default(), os.Getenv); err != nil || d != nil {
		t.Fatalf("none: detector %v, %v", d, err)
	}

	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__PROVIDER", "openai")
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__API_KEY", "sk-configured")
	for _, role := range []string{"DRAFT", "ASK", "EXTRACT", "VERIFY"} {
		t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__MODELS__"+role, "gpt-6.1-sol")
	}
	_ = os.Unsetenv("HELIX_FOUNDRY__AI__EXTRA__OPENAI__API_KEY")
	if cfg, err = load("foundry.yaml"); err != nil || cfg.detectedAI != nil || cfg.Foundry.AI.Default.Provider != "openai" {
		t.Fatalf("configured: %+v, %v", cfg, err)
	}
	// Every part reads the one test of it at start.
	if first, again := cfg.foundry(), cfg.foundry(); cfg.defaultTest == nil || first.Host.DefaultTest != cfg.defaultTest || again.Host.DefaultTest != cfg.defaultTest {
		t.Fatalf("default test = %v", cfg.defaultTest)
	}
	// An extra is read from the environment by its kind, as hosted Helix
	// sets Helix's OpenAI key beside its Claude.
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__PROVIDER", "anthropic")
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__API_KEY", "sk-ant-configured")
	for role, model := range map[string]string{"DRAFT": "claude-opus-5-5", "ASK": "claude-sonnet-5-5", "EXTRACT": "claude-haiku-5-5", "VERIFY": "claude-sonnet-5-5"} {
		t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__MODELS__"+role, model)
	}
	t.Setenv("HELIX_FOUNDRY__AI__EXTRA__OPENAI__API_KEY", "sk-extra")
	if cfg, err = load("foundry.yaml"); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Foundry.AI.Extra; len(got) != 1 || got["openai"].APIKey != "sk-extra" {
		t.Fatalf("foundry.ai.extra = %+v", got)
	}
	// One of the default's own kind is dropped, saying why by the .env's
	// variable, and the default runs without it.
	t.Setenv("HELIX_FOUNDRY__AI__EXTRA__ANTHROPIC__API_KEY", "sk-ant-extra")
	if cfg, err = load("foundry.yaml"); err != nil {
		t.Fatal(err)
	}
	if d, err := ai.NewDeployment(cfg.foundry()); err != nil || d.Current() == nil || d.Problem != "" ||
		d.Current().DroppedText() != "FOUNDRY_AI_EXTRA_ANTHROPIC_API_KEY is the default's own kind" {
		t.Fatalf("an extra of the default's kind: %+v, %v", d, err)
	}
	// An empty variable, as Compose passes one .env leaves unset, is no
	// extra: not of the default's own kind, nor beside a default found.
	t.Setenv("HELIX_FOUNDRY__AI__EXTRA__ANTHROPIC__API_KEY", "")
	if cfg, err = load("foundry.yaml"); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Foundry.AI.Extra; len(got) != 1 || got["openai"].APIKey != "sk-extra" {
		t.Fatalf("foundry.ai.extra with an empty one = %+v", got)
	}
	t.Setenv("HELIX_FOUNDRY__AI__EXTRA__OPENAI__API_KEY", "")
	for _, k := range []string{"PROVIDER", "API_KEY", "MODELS__DRAFT", "MODELS__ASK", "MODELS__EXTRACT", "MODELS__VERIFY"} {
		t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__"+k, "")
	}
	if cfg, err = load("foundry.yaml"); err != nil || cfg.detectedAI == nil || len(cfg.Foundry.AI.Extra) != 0 {
		t.Fatalf("found, with empty extras: %+v, %v", cfg, err)
	}
}

// A configured AI default that can't be used doesn't stop the install: it
// starts with none, and says why in the log and in Settings › AI models.
func TestUnusableAIDefaultStarts(t *testing.T) {
	secrets(t)
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__PROVIDER", "anthropic")
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__API_KEY", "sk-ant-configured")
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__BASE_URL", "http://127.0.0.1:1")
	for _, role := range []string{"DRAFT", "ASK", "EXTRACT", "VERIFY"} {
		t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__MODELS__"+role, "claude-sonnet-5-5")
	}
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, err := ai.NewDeployment(cfg.foundry())
	if err != nil || d.Current() != nil || d.Problem != "FOUNDRY_AI_BASE_URL is not used by anthropic" {
		t.Fatalf("deployment = %+v, %v", d, err)
	}
	var logged bytes.Buffer
	testAIDefault(context.Background(), cfg.foundry(), slog.New(slog.NewTextHandler(&logged, nil)))
	if !strings.Contains(logged.String(), "FOUNDRY_AI_BASE_URL is not used by anthropic") || strings.Contains(logged.String(), "sk-ant-configured") {
		t.Fatalf("logged %s", logged.String())
	}
}

// An extra beside a usable AI default that can't be used never takes the
// default away: it runs without the extra, which the log and Settings › AI
// models name by its .env variable.
func TestUnusableAIExtraKeepsTheDefault(t *testing.T) {
	secrets(t)
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__PROVIDER", "anthropic")
	t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__API_KEY", "sk-ant-configured")
	for _, role := range []string{"DRAFT", "ASK", "EXTRACT", "VERIFY"} {
		t.Setenv("HELIX_FOUNDRY__AI__DEFAULT__MODELS__"+role, "claude-sonnet-5-5")
	}
	t.Setenv("HELIX_FOUNDRY__AI__EXTRA__ANTHROPIC__API_KEY", "sk-ant-extra")
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, err := ai.NewDeployment(cfg.foundry())
	if err != nil || d.Problem != "" {
		t.Fatalf("deployment = %+v, %v", d, err)
	}
	cur := d.Current()
	if cur == nil || cur.Settings.Provider != (ai.Anthropic{}) || len(cur.Extras) != 0 ||
		cur.DroppedText() != "FOUNDRY_AI_EXTRA_ANTHROPIC_API_KEY is the default's own kind" {
		t.Fatalf("current = %+v", cur)
	}
	var logged bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	testAIDefault(ctx, cfg.foundry(), slog.New(slog.NewTextHandler(&logged, nil)))
	if !strings.Contains(logged.String(), "FOUNDRY_AI_EXTRA_ANTHROPIC_API_KEY is the default's own kind") || strings.Contains(logged.String(), "sk-ant-") {
		t.Fatalf("logged %s", logged.String())
	}
}
