// Package config is Foundry's configuration: what its API, services and
// workers read. A host loads it from its own configuration under fixed keys
// (koanf tags, with HELIX_ environment overrides), so the same settings mean
// the same thing in every deployment:
//
//	foundry.*                Foundry           connectors, sync, ontologies, AI, documents, graph, read, ask, enrichment, events, notify, agent, slack
//	billing.autumn.foundry.* Billing           the plan catalog, the AI each plan includes and the checkout return page
//	backend.foundry_read.*   Read              where the API reaches foundry-read
//
// Host is set by the host itself, never loaded. Defaults is every setting's
// default, and Validate checks a process's settings before it starts.
package config

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Config is everything Foundry reads of its configuration.
type Config struct {
	// Foundry is the foundry block.
	Foundry Foundry
	// Billing is the plan catalog, in rank order with the free plan first,
	// how much AI each plan includes and from when that decides, and the page
	// checkout returns to.
	Billing Billing
	// Read is where the API reaches the foundry-read service.
	Read ReadClient
	// Host is what the host running Foundry says of itself.
	Host Host
}

// Host is what the host running Foundry sets, rather than loads.
type Host struct {
	// Local is a standalone install on one machine: one owner, nothing sold,
	// every model provider kind, Ollama included, open to the owner, and a
	// HelixDB that checks no gateway key.
	Local bool
	// LocalMail is set by a standalone install that sends email through its
	// own SMTP server (local.mail). A hosted deployment leaves it unset: its
	// host sends mail. SendsMail reads it.
	LocalMail bool
	// GatewayKey is the bearer token Foundry's graph queries send to the
	// databases' gateway. Without one they are refused, unless Local, which
	// sends none.
	GatewayKey string
	// DetectedAI is set only by a local install whose foundry.ai.default
	// names no provider: the default it found on its machine, which may
	// change while it runs (it looks again as an owner opens Settings › AI
	// models). Every resolve reads it. nil hosted.
	DetectedAI *LiveAIDefault
	// DefaultTest is set only by a local install whose foundry.ai.default
	// names a provider: what testing that default once it started found,
	// which every resolve of it reads. nil hosted.
	DefaultTest *LiveAIReport
}

// SendsMail reports whether Foundry emails people here: hosted, the host
// sends mail; a standalone install, only once its owner set up SMTP
// (LocalMail). The API's say of it (an agent's notify step emails, a first
// draft's email) and the workers that queue and send emails all read this
// one value, so they never disagree.
func (h Host) SendsMail() bool { return !h.Local || h.LocalMail }

// Hold is a cap Foundry holds as a constant, of n (a workspace's document
// sets, say): n hosted, and none on a standalone install, whose owner
// answers for it.
func (h Host) Hold(n int64) model.Cap {
	if h.Local {
		return model.NoCap
	}
	return model.Cap(n)
}

// LiveAIReport is what testing a default model provider found, as the ai
// package's ProbeReport writes it in JSON: empty until a test ends, then
// replaced by Store, and every reader sees the new one.
type LiveAIReport struct {
	v atomic.Pointer[[]byte]
}

// Load is the report last stored, or nil before any.
func (l *LiveAIReport) Load() []byte {
	if r := l.v.Load(); r != nil {
		return *r
	}
	return nil
}

// Store makes report the one in force.
func (l *LiveAIReport) Store(report []byte) { l.v.Store(&report) }

// LiveAIDefault is a default model provider that may change while the
// process runs: Store replaces it, and every reader sees the new one.
type LiveAIDefault struct {
	v atomic.Pointer[DetectedAIDefault]
}

// DetectedAIDefault is a default found on the machine.
type DetectedAIDefault struct {
	// Default is the provider found, read as foundry.ai.default is; its
	// Provider is "" when none was.
	Default AIDefault
	// Extra are the other providers found with a key, read as
	// foundry.ai.extra is: Founder's turns on Default may also run on them.
	Extra map[string]AIExtra
	// Summary says, for the owner, what is used and why, or what was looked
	// for and how to set a provider up. It never holds a key.
	Summary string
	At      time.Time
}

// Load is the default last stored, or none found yet (the zero value).
func (l *LiveAIDefault) Load() DetectedAIDefault {
	if d := l.v.Load(); d != nil {
		return *d
	}
	return DetectedAIDefault{}
}

// Store makes d the default.
func (l *LiveAIDefault) Store(d DetectedAIDefault) { l.v.Store(&d) }

// Foundry is the foundry block: connectors and their credentials, syncs,
// ontologies and their models, documents, graph loads, reads, questions,
// People enrichment, event sources, the emails Foundry sends and the
// reminders people ask for on its landing page, the Assistant, and the
// Slack app that brings it to Slack.
type Foundry struct {
	Connectors  ConnectorsConfig  `koanf:"connectors"`
	Sync        SyncConfig        `koanf:"sync"`
	Ontology    OntologyConfig    `koanf:"ontology"`
	AI          AIConfig          `koanf:"ai"`
	Documents   DocumentsConfig   `koanf:"documents"`
	Graph       GraphConfig       `koanf:"graph"`
	Read        ReadConfig        `koanf:"read"`
	Ask         AskConfig         `koanf:"ask"`
	Enrichment  EnrichmentConfig  `koanf:"enrichment"`
	Events      EventsConfig      `koanf:"events"`
	Notify      NotifyConfig      `koanf:"notify"`
	Reminders   RemindersConfig   `koanf:"reminders"`
	Heal        HealConfig        `koanf:"heal"`
	Workflows   WorkflowsConfig   `koanf:"workflows"`
	Reviews     ReviewsConfig     `koanf:"reviews"`
	Agent       AssistantConfig   `koanf:"agent"`
	Dashboards  DashboardsConfig  `koanf:"dashboards"`
	Automations AutomationsConfig `koanf:"automations"`
	Slack       SlackConfig       `koanf:"slack"`
	Gmail       GmailConfig       `koanf:"gmail"`
	Onboarding  OnboardingConfig  `koanf:"onboarding"`
	Audit       AuditConfig       `koanf:"audit"`
}

// AuditConfig drives the workspace audit log (package audit,
// foundry_audit_events): how long its events are kept. The sync worker
// deletes older ones every hour, and every event of a deleted workspace
// whatever its age.
type AuditConfig struct {
	// Retention is how long an event is kept; 0 keeps every one. Otherwise
	// at least MinAuditRetention.
	Retention time.Duration `koanf:"retention"`
}

// MinAuditRetention is the shortest retention foundry.audit.retention takes
// besides 0: a month, so a Free workspace's 30 days of history always
// holds.
const MinAuditRetention = 720 * time.Hour

func (a AuditConfig) validate() error {
	if a.Retention < 0 || a.Retention > 0 && a.Retention < MinAuditRetention {
		return fmt.Errorf("foundry.audit.retention is %s; it must be 0 (forever) or at least %s", a.Retention, MinAuditRetention)
	}
	return nil
}

// OnboardingConfig drives what helps a person set up their first
// ontology.
type OnboardingConfig struct {
	Research CompanyResearchConfig `koanf:"research"`
}

// CompanyResearchConfig bounds company research (server/api/company_research.go):
// the API's model calls that read a company's website and draft a new
// ontology's goal, at once, on the workspace's model; and, apart from
// those, plan advice (foundry.ontology.plan_advice, AdviseOntologyPlan).
// Each is counted before it is made, and charged what it spent after,
// whatever came of it.
type CompanyResearchConfig struct {
	// PerUserPerHour is how many calls one person makes in an hour:
	// research and goals together, or advice alone. Both limits may be -1,
	// no cap, on a self-hosted install.
	PerUserPerHour model.Cap `koanf:"per_user_per_hour"`
	// MonthlyUSD is a workspace's monthly budget for them, apart from every
	// other: a call is made only while what the month spent plus the
	// call's worst case fits it.
	MonthlyUSD float64 `koanf:"monthly_usd"`
}

// MonthlyMicros is MonthlyUSD in millionths of a US dollar.
func (r CompanyResearchConfig) MonthlyMicros() model.Cap { return capMicros(r.MonthlyUSD) }

// validate checks the limits at key, their place in the config.
func (r CompanyResearchConfig) validate(key string) error {
	switch {
	case r.PerUserPerHour == 0:
		return fmt.Errorf("%s.per_user_per_hour must be positive", key)
	case r.MonthlyUSD == 0:
		return fmt.Errorf("%s.monthly_usd must be positive", key)
	}
	return nil
}

// DashboardsConfig drives dashboards (package dashboard, server/api/dashboards.go).
type DashboardsConfig struct {
	// PublicEnabled lets owners and admins publish a dashboard's snapshot at a
	// public link, served by the foundry-events door. Off, publishing is
	// refused and every link answers not found at once. A standalone install
	// never publishes, whatever it says (PublicDashboards).
	PublicEnabled bool `koanf:"public_enabled"`
}

// PublicDashboards reports whether dashboards may be published at public
// links: foundry.dashboards.public_enabled, and never on a standalone install.
func (c *Config) PublicDashboards() bool {
	return c.Foundry.Dashboards.PublicEnabled && !c.Host.Local
}

// ReadConfig drives the foundry-read service, which reads Foundry
// ontology loads for the backend through the ontology agent sidecar of its
// pod, the sidecar reaching each database through a read-only proxy.
type ReadConfig struct {
	GRPC ServiceGRPCConfig `koanf:"grpc"`
	HTTP ServiceHTTPConfig `koanf:"http"`
	// AgentAddr is the sidecar's loopback gRPC address.
	AgentAddr string `koanf:"agent_addr"`
}

// Roles are the parts of Foundry one process runs. Validate checks the
// settings each of them reads, beside those every part shares.
type Roles struct {
	// API serves Foundry's API.
	API bool
	// Read is the foundry-read service; Events the foundry-events door.
	Read, Events bool
	// The workers, by their tasks: foundry-sync-worker,
	// foundry-document-worker, foundry-ontology-worker, foundry-graph-worker,
	// foundry-ask-worker, foundry-enrichment-worker,
	// foundry-notify-worker and foundry-heal-worker.
	SyncWorker, DocumentWorker, OntologyWorker, GraphWorker, AskWorker, EnrichmentWorker, NotifyWorker, HealWorker bool
	// AgentWorker is the foundry-agent-worker, the Assistant's turns.
	AgentWorker bool
	// AutomationWorker is the foundry-automation-worker: it fires
	// automations and walks their runs, its Assistant steps queued as the
	// Assistant's turns, so it calls no model itself.
	AutomationWorker bool
	// SlackWorker is the foundry-slack-worker: it turns Slack's messages
	// into the Assistant's turns and posts what they say, so it calls no
	// model itself.
	SlackWorker bool
}

// modelCalls reports whether the roles call models: the workers that draft,
// load and answer, the Assistant's, and foundry-read, which titles. The API
// only reads and saves the setting.
func (r Roles) modelCalls() bool {
	return r.OntologyWorker || r.GraphWorker || r.AskWorker || r.AgentWorker || r.Read
}

// Validate checks c for a process that runs roles, beyond what each value's
// type says: a standalone install's own rules first (Host.Local), then each
// role's settings, then those every part of Foundry shares. A host that runs
// the foundry-events door alone checks foundry.events with
// EventsEndpointConfig.Validate and EventsConfig.Validate instead, as that
// process reads nothing else.
func (c *Config) Validate(roles Roles) error {
	if c.Host.Local {
		if err := c.validateLocal(); err != nil {
			return err
		}
	}
	if err := c.validateCaps(); err != nil {
		return err
	}
	if err := c.validateRoles(roles); err != nil {
		return err
	}
	f := c.Foundry
	for _, check := range []func() error{c.Billing.validate, f.Documents.validate, f.Connectors.validate, f.Sync.validateLimits, f.Events.Validate,
		f.Reminders.Validate, f.Audit.validate} {
		if err := check(); err != nil {
			return err
		}
	}
	if f.Graph.RemapInPlace && !f.Ontology.SplitSubgraphs {
		return fmt.Errorf("foundry.graph.remap_in_place needs foundry.ontology.split_subgraphs")
	}
	if f.Events.MaxExtracted > f.Documents.MaxPerStream {
		return fmt.Errorf("foundry.events.max_extracted is %d; it must be at most foundry.documents.max_per_stream (%d), the most a stream keeps",
			f.Events.MaxExtracted, f.Documents.MaxPerStream)
	}
	return nil
}

// FoundryAt is the foundry block as it holds at now: itself, or, once the AI
// each plan includes decides what runs (Billing.AllowanceDecides), without
// monthly budgets. What bounds one run, an hour or what runs at once stays.
func (c *Config) FoundryAt(now time.Time) Foundry {
	if c.Billing.AllowanceDecides(now) {
		return c.Foundry.WithoutMonthlyBudgets()
	}
	return c.Foundry
}

// WithoutMonthlyBudgets is f with no cap on what any kind of AI work may
// cost a workspace, or one of its sets or grantees, in a month.
func (f Foundry) WithoutMonthlyBudgets() Foundry {
	for _, usd := range []*float64{
		&f.Agent.MonthlyUSD, &f.Ask.MonthlyUSD, &f.Ask.GranteeMonthlyUSD, &f.Automations.MonthlyUSD, &f.Documents.DeepRead.MonthlyUSD,
		&f.Events.MaxSystemUSDPerSourceMonth, &f.Events.MaxSystemUSDPerWorkspaceMonth, &f.Graph.MonthlyUSD, &f.Onboarding.Research.MonthlyUSD,
		&f.Ontology.PlanAdvice.MonthlyUSD, &f.Reviews.Advise.MonthlyUSD, &f.Workflows.Assess.MonthlyUSD,
	} {
		*usd = noCapUSD
	}
	return f
}

// noCapUSD is a monthly budget in dollars that is no cap, as model.NoCap is
// for a count.
const noCapUSD = float64(model.NoCap)

// capMicros is a monthly budget in dollars as a cap in millionths of one:
// model.NoCap for noCapUSD.
func capMicros(usd float64) model.Cap {
	if usd == noCapUSD {
		return model.NoCap
	}
	return model.Cap(math.Round(usd * 1e6))
}

// validateCaps checks every setting that may be -1, no cap: a hosted
// deployment may never set it, so none is uncapped by a mistake in its
// config, and any other negative is no cap's value anywhere. What 0 means is
// each setting's own (validateRoles): refused, or nothing may be spent.
func (c *Config) validateCaps() error {
	f := c.Foundry
	for _, limit := range []struct {
		key   string
		value float64
	}{
		{"foundry.ai.probe.per_hour", float64(f.AI.Probe.PerHour)},
		{"foundry.agent.monthly_usd", f.Agent.MonthlyUSD},
		{"foundry.agent.per_hour", float64(f.Agent.PerHour)},
		{"foundry.ask.monthly_usd", f.Ask.MonthlyUSD},
		{"foundry.ask.per_hour", float64(f.Ask.PerHour)},
		{"foundry.ask.grantee_monthly_usd", f.Ask.GranteeMonthlyUSD},
		{"foundry.ask.grantee_per_hour", float64(f.Ask.GranteePerHour)},
		{"foundry.automations.max_per_workspace", float64(f.Automations.MaxPerWorkspace)},
		{"foundry.automations.monthly_usd", f.Automations.MonthlyUSD},
		{"foundry.automations.runs_per_day", float64(f.Automations.RunsPerDay)},
		{"foundry.documents.deep_read.monthly_usd", f.Documents.DeepRead.MonthlyUSD},
		{"foundry.documents.max_per_workspace", float64(f.Documents.MaxPerWorkspace)},
		{"foundry.graph.monthly_usd", f.Graph.MonthlyUSD},
		{"foundry.onboarding.research.monthly_usd", f.Onboarding.Research.MonthlyUSD},
		{"foundry.onboarding.research.per_user_per_hour", float64(f.Onboarding.Research.PerUserPerHour)},
		{"foundry.ontology.max_document_sets", float64(f.Ontology.MaxDocumentSets)},
		{"foundry.ontology.max_tables", float64(f.Ontology.MaxTables)},
		{"foundry.ontology.per_hour", float64(f.Ontology.PerHour)},
		{"foundry.ontology.plan_advice.monthly_usd", f.Ontology.PlanAdvice.MonthlyUSD},
		{"foundry.ontology.plan_advice.per_user_per_hour", float64(f.Ontology.PlanAdvice.PerUserPerHour)},
		{"foundry.reviews.advise.monthly_usd", f.Reviews.Advise.MonthlyUSD},
		{"foundry.workflows.assess.monthly_usd", f.Workflows.Assess.MonthlyUSD},
	} {
		switch {
		case limit.value == noCapUSD && !c.Host.Local:
			return fmt.Errorf("%s is -1 (no cap), which only a self-hosted install may set", limit.key)
		case limit.value != noCapUSD && !(limit.value >= 0) || math.IsInf(limit.value, 0):
			return fmt.Errorf("%s is %v; it must be positive, or -1 for no cap on a self-hosted install", limit.key, limit.value)
		}
	}
	return nil
}

// validateLocal checks a standalone install's Foundry settings: its own
// settings complete, and nothing a hosted deployment alone has.
func (c *Config) validateLocal() error {
	// Each of these leaves a feature Unavailable rather than failing to start.
	for _, required := range []struct{ name, value string }{
		{"foundry.sync.data_bucket", c.Foundry.Sync.DataBucket},
		{"foundry.connectors.current_key", c.Foundry.Connectors.CurrentKey},
		{"backend.foundry_read.address", c.Read.Address},
	} {
		if strings.TrimSpace(required.value) == "" {
			return fmt.Errorf("local mode needs %s", required.name)
		}
	}
	// With no plan sold every workspace is on the first: locally the only one.
	plans := c.Billing.Plans
	if len(plans) != 1 || plans[0].AutumnPlanID != "" {
		return fmt.Errorf("local mode sells no plan: billing.autumn.foundry.plans must be one plan with no autumn_plan_id")
	}
	// Model work runs on the install's own key or its owner's.
	if !c.Billing.AllowanceFrom.IsZero() {
		return fmt.Errorf("local mode limits no AI work: remove billing.autumn.foundry.allowance_from")
	}
	// Clay sends only through the foundry-events door, a hosted role an
	// install hasn't (below), so an install offers every kind but Clay
	// (cmd/foundry's defaults).
	for _, kind := range ConnectorKinds() {
		if kind != model.ConnectorKindClay && !slices.Contains(c.Foundry.Connectors.Kinds, kind) {
			return fmt.Errorf("local mode offers every connector kind: foundry.connectors.kinds lacks %q", kind)
		}
	}
	// A boost lifts a database's limit at the gateway and waits for its sync;
	// the local HelixDB has neither.
	if c.Foundry.Graph.LoadRateLimit.Enabled() {
		return fmt.Errorf("local mode has no gateway to rate limit: remove foundry.graph.load_rate_limit")
	}
	// The foundry-events door is a hosted role, and so is the MCP that gives
	// senders its URL.
	if c.Foundry.Events.Endpoint.PublicURL != "" {
		return fmt.Errorf("local mode has no API sources HTTP door: remove foundry.events.endpoint.public_url")
	}
	// Reminders come through that door, from the hosted site's landing
	// page, which an install doesn't have.
	if c.Foundry.Reminders.SecretSHA256 != "" {
		return fmt.Errorf("local mode takes no reminders: remove foundry.reminders.secret_sha256")
	}
	// Slack reaches an install through Helix's relay, which holds the app's
	// secrets.
	if c.Foundry.Slack.ClientSecret != "" || c.Foundry.Slack.SigningSecret != "" {
		return fmt.Errorf("local mode has no Slack app of its own: remove foundry.slack.client_secret and signing_secret")
	}
	// A person's Slack sign-in is to Helix's app, which an install reaches
	// only through the relay, which carries no user token.
	if c.Foundry.Slack.UserSearch != SlackUserSearchOff {
		return fmt.Errorf("local mode has no Slack search as each person: remove foundry.slack.user_search")
	}
	// Reading a person's Gmail takes a Google OAuth client Google reviewed,
	// which is Helix's.
	if c.Foundry.Gmail.On() {
		return fmt.Errorf("local mode reads no one's Gmail: remove foundry.gmail.workspaces")
	}
	return nil
}

// localName is name, the local/.env variable that sets a setting, on an
// install (a team install's chart names them in its README), and nothing
// hosted, whose settings no .env sets.
func (c *Config) localName(name string) string {
	if c.Host.Local {
		return name
	}
	return ""
}

// validateRoles checks that every role the process runs has its listeners,
// its sidecar and its own settings.
func (c *Config) validateRoles(roles Roles) error {
	f := c.Foundry
	if roles.Read {
		if err := c.validateReadService(); err != nil {
			return err
		}
	}
	if roles.Events {
		if err := f.Events.Endpoint.Validate(f.Events.MaxSendBytes); err != nil {
			return err
		}
	}
	if roles.NotifyWorker {
		if err := f.Notify.Validate(); err != nil {
			return err
		}
	}
	if roles.HealWorker && f.Heal.Enabled {
		if err := c.validateHealWorker(); err != nil {
			return err
		}
	}
	if roles.SyncWorker {
		if err := c.validateSyncWorker(); err != nil {
			return err
		}
	}
	if roles.DocumentWorker {
		if err := c.validateDocumentWorker(); err != nil {
			return err
		}
	}
	if roles.OntologyWorker {
		if err := c.validateOntologyWorker(); err != nil {
			return err
		}
	}
	if roles.GraphWorker {
		if err := c.validateGraphWorker(); err != nil {
			return err
		}
	}
	// The document worker deep-reads; the API queues deep reads and reports
	// their cap.
	if roles.DocumentWorker || roles.API {
		if err := f.Documents.DeepRead.validate(); err != nil {
			return err
		}
	}
	// The graph worker advises; the API reports advice's cap.
	if roles.GraphWorker || roles.API {
		if err := f.Reviews.Advise.validate(); err != nil {
			return err
		}
	}
	if roles.AskWorker {
		if err := c.validateAskWorker(); err != nil {
			return err
		}
	}
	if roles.API {
		if err := f.Onboarding.Research.validate("foundry.onboarding.research"); err != nil {
			return err
		}
		if err := f.Ontology.PlanAdvice.validate("foundry.ontology.plan_advice"); err != nil {
			return err
		}
	}
	// The API checks a workspace's limits when a question is asked; the worker when it claims one.
	if roles.API || roles.AskWorker {
		if err := f.Ask.validate(); err != nil {
			return err
		}
		if err := f.Workflows.Assess.validate(); err != nil {
			return err
		}
	}
	if roles.AgentWorker && f.Agent.Enabled {
		if err := c.validateAgentWorker(); err != nil {
			return err
		}
	}
	// The API checks a user's limits when they send; the worker when it claims.
	if (roles.API || roles.AgentWorker) && f.Agent.Enabled {
		if err := f.Agent.validate(); err != nil {
			return err
		}
	}
	// The API and the automation worker check automations' caps, and the
	// agent worker claims their turns under them, whether or not automations
	// are on here: another process may queue them.
	if (roles.API || roles.AutomationWorker) && f.Automations.Enabled || roles.AgentWorker && f.Agent.Enabled {
		if err := f.Automations.validate(); err != nil {
			return err
		}
	}
	if err := f.Gmail.validate(roles, f.Agent); err != nil {
		return err
	}
	if err := f.Slack.validate(roles, c.Host.Local, f.Agent); err != nil {
		return err
	}
	if roles.SlackWorker && f.Slack.Enabled && f.Slack.Feed.Enabled && f.Sync.DataBucket == "" {
		// The worker folds each feed's days into its mirror there.
		return fmt.Errorf("foundry.sync.data_bucket must be set when 'foundry-slack-worker' is in tasks and foundry.slack.feed is on: it holds the feeds' day mirror")
	}
	if roles.AutomationWorker && f.Automations.Enabled {
		if err := c.validateAutomationWorker(); err != nil {
			return err
		}
	}
	// The API reads and saves the setting; the workers and foundry-read
	// make the model calls.
	if roles.modelCalls() || roles.API || roles.SyncWorker {
		if err := f.AI.validate(c.Host.Local, roles.modelCalls()); err != nil {
			return err
		}
	}
	if p := f.AI.Probe; roles.AskWorker && f.Agent.Enabled && p.Lease < p.Timeout+AIProbeOverhead+AIToolCheckTimeout {
		return fmt.Errorf("foundry.ai.probe.lease %s must be at least its timeout %s plus %s, and %s for Founder's tool check while foundry.agent is on",
			p.Lease, p.Timeout, AIProbeOverhead, AIToolCheckTimeout)
	}
	if roles.API && f.Ontology.PerHour == 0 {
		return fmt.Errorf("foundry.ontology.per_hour must be positive")
	}
	if (roles.API || roles.OntologyWorker) && (f.Ontology.MaxTables == 0 || f.Ontology.MaxDocumentSets == 0) {
		return fmt.Errorf("foundry.ontology max_tables and max_document_sets must be positive")
	}
	if (roles.API || roles.OntologyWorker || roles.NotifyWorker) && f.Ontology.AnswerDays < 1 {
		return fmt.Errorf("foundry.ontology.answer_days must be positive")
	}
	if roles.OntologyWorker && f.Ontology.MaxQuestionRounds < 1 {
		return fmt.Errorf("foundry.ontology.max_question_rounds must be positive")
	}
	if o := f.Ontology; roles.OntologyWorker && (o.Concurrency < 1 || o.MaxRunningPerWorkspace < 1) {
		return fmt.Errorf("foundry.ontology concurrency and max_running_per_workspace must be positive")
	}
	if roles.EnrichmentWorker {
		if err := c.validateEnrichmentWorker(); err != nil {
			return err
		}
	}
	return nil
}

// validateReadService checks what the role needs set for foundry-read: its listeners and its agent sidecar.
func (c *Config) validateReadService() error {
	f := c.Foundry
	r := f.Read
	switch {
	case r.GRPC.Listen == "" || r.HTTP.Listen == "":
		return fmt.Errorf("foundry.read grpc.listen and http.listen must be set when 'foundry-read' is in services")
	case r.AgentAddr == "":
		return fmt.Errorf("foundry.read.agent_addr must be set when 'foundry-read' is in services")
	case !loopback(r.AgentAddr):
		return fmt.Errorf("foundry.read.agent_addr must be a loopback address, not %q: model keys reach the agent in plaintext", r.AgentAddr)
	}
	return nil
}

// validateHealWorker checks what the role needs set for the heal worker: its own settings and the graph worker's sidecar it audits on.
func (c *Config) validateHealWorker() error {
	f := c.Foundry
	g := f.Graph
	switch err := f.Heal.Validate(); {
	case err != nil:
		return err
	case g.Agent.Addr == "" || !loopback(g.Agent.Addr):
		return fmt.Errorf("foundry.graph.agent.addr must be a loopback address when 'foundry-heal-worker' is in tasks: it audits on the graph worker's sidecar")
	case g.HelixTimeoutSecs < 1:
		return fmt.Errorf("foundry.graph.helix_timeout_secs must be positive when 'foundry-heal-worker' is in tasks")
	}
	return nil
}

// validateSyncWorker checks what the role needs set for the sync worker: its listener, the data bucket, the connector keys and its timings.
func (c *Config) validateSyncWorker() error {
	f := c.Foundry
	s := f.Sync
	switch {
	case s.HTTP.Listen == "":
		return fmt.Errorf("foundry.sync.http.listen must be set when 'foundry-sync-worker' is in tasks")
	case s.DataBucket == "":
		return fmt.Errorf("foundry.sync.data_bucket must be set when 'foundry-sync-worker' is in tasks")
	case !f.Connectors.Enabled():
		return fmt.Errorf("foundry.connectors keys must be set when 'foundry-sync-worker' is in tasks")
	case s.PollInterval <= 0 || s.Lease <= 0 || s.Timeout <= 0 || s.MaxAttempts < 1 || s.MaxRowsPerTable < 1:
		return fmt.Errorf("foundry.sync poll_interval, lease, timeout, max_attempts and max_rows_per_table must be positive")
	case s.Concurrency < 1 || s.MaxRunningPerWorkspace < 1:
		return fmt.Errorf("foundry.sync concurrency and max_running_per_workspace must be positive")
	case s.SchedulePoll <= 0 || s.ScheduleBatch < 1 || s.RefreshPoll <= 0 || s.ReplacedSnapshotGrace <= 0 || s.ChangeRetention <= 0:
		return fmt.Errorf("foundry.sync schedule_poll, schedule_batch, refresh_poll, replaced_snapshot_grace and change_retention must be positive")
	}
	return nil
}

// validateDocumentWorker checks what the role needs set for the document worker: the data bucket and its timings.
func (c *Config) validateDocumentWorker() error {
	f := c.Foundry
	w := f.Documents.Worker
	switch {
	case f.Sync.DataBucket == "":
		return fmt.Errorf("foundry.sync.data_bucket must be set when 'foundry-document-worker' is in tasks")
	case w.PollInterval <= 0 || w.Timeout <= 0 || w.RetryBackoff <= 0 || w.MaxPages < 1:
		return fmt.Errorf("foundry.documents.worker poll_interval, timeout, retry_backoff and max_pages must be positive")
	case w.Lease < 30*time.Second:
		// Renewed every third of it; shorter would lapse on a slow renewal and read a file twice.
		return fmt.Errorf("foundry.documents.worker.lease must be at least 30s")
	}
	return nil
}

// validateOntologyWorker checks what the role needs set for the ontology worker: its listener, the data bucket, its timings and its agent sidecar.
func (c *Config) validateOntologyWorker() error {
	f := c.Foundry
	o := f.Ontology
	limits := o.Agent.Limits
	switch {
	case o.HTTP.Listen == "":
		return fmt.Errorf("foundry.ontology.http.listen must be set when 'foundry-ontology-worker' is in tasks")
	case f.Sync.DataBucket == "":
		return fmt.Errorf("foundry.sync.data_bucket must be set when 'foundry-ontology-worker' is in tasks")
	case o.PollInterval <= 0 || o.Lease <= 0 || o.Timeout <= 0 || o.MaxAttempts < 1:
		return fmt.Errorf("foundry.ontology poll_interval, lease, timeout and max_attempts must be positive")
	case o.Agent.Addr == "" || o.Agent.WorkDir == "":
		return fmt.Errorf("foundry.ontology.agent addr and work_dir must be set when 'foundry-ontology-worker' is in tasks")
	case !loopback(o.Agent.Addr):
		return fmt.Errorf("foundry.ontology.agent.addr must be a loopback address, not %q: model keys reach the agent in plaintext", o.Agent.Addr)
	case limits.MaxUSD <= 0 || limits.MaxSteps < 1 || limits.MaxWallSecs < 1:
		return fmt.Errorf("foundry.ontology.agent.limits must be positive")
	case o.Agent.MaxWorkBytes <= 0 || o.Agent.CacheKeepBytes < 0:
		return fmt.Errorf("foundry.ontology.agent.max_work_bytes must be positive, and cache_keep_bytes not negative")
	case o.Timeout < time.Duration(limits.MaxWallSecs)*time.Second+AgentAttemptMargin:
		return fmt.Errorf("foundry.ontology.timeout %s must be at least agent.limits.max_wall_secs %ds plus %s for downloads and the call's tail",
			o.Timeout, limits.MaxWallSecs, AgentAttemptMargin)
	}
	return nil
}

// validateGraphWorker checks what the role needs set for the graph worker: its listener, the data bucket, its agent sidecar, its timings, budgets and retention.
func (c *Config) validateGraphWorker() error {
	f := c.Foundry
	g := f.Graph
	switch {
	case g.HTTP.Listen == "":
		return fmt.Errorf("foundry.graph.http.listen must be set when 'foundry-graph-worker' is in tasks")
	case f.Sync.DataBucket == "":
		return fmt.Errorf("foundry.sync.data_bucket must be set when 'foundry-graph-worker' is in tasks")
	case g.Agent.Addr == "" || g.Agent.WorkDir == "":
		return fmt.Errorf("foundry.graph.agent addr and work_dir must be set when 'foundry-graph-worker' is in tasks")
	case !loopback(g.Agent.Addr):
		return fmt.Errorf("foundry.graph.agent.addr must be a loopback address, not %q: model keys reach the agent in plaintext", g.Agent.Addr)
	case g.Agent.MaxWorkBytes <= 0 || g.Agent.CacheKeepBytes < 0:
		return fmt.Errorf("foundry.graph.agent.max_work_bytes must be positive, and cache_keep_bytes not negative")
	case g.PollInterval <= 0 || g.Lease <= 0 || g.Concurrency < 1 || g.MaxRunningPerWorkspace < 1 || g.Timeout <= 0 || g.MaxAttempts < 1 || g.ShutdownDrain <= 0:
		return fmt.Errorf("foundry.graph poll_interval, lease, concurrency, max_running_per_workspace, timeout, max_attempts and shutdown_drain must be positive")
	case g.HelixTimeoutSecs < 1 || g.ChunkRows < 1 || g.DocumentsInFlight < 1:
		return fmt.Errorf("foundry.graph helix_timeout_secs, chunk_rows and documents_in_flight must be positive")
	case g.Lease < g.GraphRetryFloor() || g.RetryBackoff < g.GraphRetryFloor():
		// An attempt stops writing a Helix timeout before its lease could lapse (the rest is its time between
		// renewals), and a retry reads the store once a write that timed out has committed or not.
		return c.graphFloorError(g)
	case g.MaxJobUSD <= 0 || g.MonthlyUSD > 0 && g.MonthlyUSD < g.MaxJobUSD:
		return fmt.Errorf("foundry.graph max_job_usd must be positive and monthly_usd at least max_job_usd, or 0 to spend nothing")
	case g.RebuildEvery <= 0:
		return fmt.Errorf("foundry.graph.rebuild_every must be positive")
	case g.RetainLoads < 1:
		return fmt.Errorf("foundry.graph.retain_loads must be at least 1: the current load is always kept")
	case g.DeleteBatch < 1 || g.DeleteBatch > 5000:
		return fmt.Errorf("foundry.graph.delete_batch must be 1 to 5000, the ontology agent's limit")
	case f.Enrichment.MaxPeople < 1 || int64(f.Enrichment.MaxPeople) > math.MaxUint32:
		return fmt.Errorf("foundry.enrichment.max_people must be 1 to %d", uint32(math.MaxUint32))
	}
	if err := g.LoadRateLimit.validate(); err != nil {
		return err
	}
	return nil
}

// validateAskWorker checks what the role needs set for the ask worker: its listener, its agent sidecar and its timings.
func (c *Config) validateAskWorker() error {
	f := c.Foundry
	a := f.Ask
	switch {
	case a.HTTP.Listen == "":
		return fmt.Errorf("foundry.ask.http.listen must be set when 'foundry-ask-worker' is in tasks")
	case a.Agent.Addr == "":
		return fmt.Errorf("foundry.ask.agent.addr must be set when 'foundry-ask-worker' is in tasks")
	case !loopback(a.Agent.Addr):
		return fmt.Errorf("foundry.ask.agent.addr must be a loopback address, not %q: model keys reach the agent in plaintext", a.Agent.Addr)
	case a.PollInterval <= 0 || a.Lease <= 0 || a.Concurrency < 1 || a.MaxAttempts < 1 || a.RetryBackoff <= 0 || a.Defer <= 0:
		return fmt.Errorf("foundry.ask poll_interval, lease, concurrency, max_attempts, retry_backoff and defer must be positive")
	case a.HelixTimeoutSecs < 1:
		return fmt.Errorf("foundry.ask.helix_timeout_secs must be positive")
	case a.Lease < 2*time.Duration(a.HelixTimeoutSecs)*time.Second:
		// An attempt stops reading a Helix timeout before its lease could lapse; the rest is its time between renewals.
		return fmt.Errorf("foundry.ask.lease %s must be at least twice helix_timeout_secs (%ds)", a.Lease, a.HelixTimeoutSecs)
	}
	return nil
}

// validateAgentWorker checks what the role needs set for the agent worker: its listener and its timings.
func (c *Config) validateAgentWorker() error {
	f := c.Foundry
	a := f.Agent
	switch {
	case a.HTTP.Listen == "":
		return fmt.Errorf("foundry.agent.http.listen must be set when 'foundry-agent-worker' is in tasks")
	case a.PollInterval <= 0 || a.Lease < 30*time.Second || a.Concurrency < 1 || a.MaxAttempts < 1 || a.RetryBackoff <= 0 || a.Defer <= 0:
		return fmt.Errorf("foundry.agent poll_interval, concurrency, max_attempts, retry_backoff and defer must be positive, and lease at least 30s")
	}
	return nil
}

// validateAutomationWorker checks what the role needs set for the automation worker: its listener and its timings.
func (c *Config) validateAutomationWorker() error {
	f := c.Foundry
	a := f.Automations
	switch {
	case a.HTTP.Listen == "":
		return fmt.Errorf("foundry.automations.http.listen must be set when 'foundry-automation-worker' is in tasks")
	case a.PollInterval <= 0 || a.Lease < MinAutomationLease || a.MaxAttempts < 1 || a.RetryBackoff <= 0 || a.Settle <= 0 || a.WatchEvery <= 0 ||
		a.WatchBatch < 1 || a.FailureBackoff <= 0 || a.StepWait <= 0:
		return fmt.Errorf("foundry.automations poll_interval, max_attempts, retry_backoff, settle, watch_every, watch_batch, failure_backoff and step_wait must be positive, and lease at least %s (twice an action step's timeout)", MinAutomationLease)
	case f.Sync.Timeout <= 0 || f.Sync.MaxAttempts < 1:
		// How long a step waits for the sync it started.
		return fmt.Errorf("foundry.sync timeout and max_attempts must be positive when 'foundry-automation-worker' is in tasks")
	}
	return nil
}

// validateEnrichmentWorker checks what the role needs set for the enrichment worker: the data bucket, the graph lease its sweep waits out, and its own settings.
func (c *Config) validateEnrichmentWorker() error {
	f := c.Foundry
	if f.Sync.DataBucket == "" {
		return fmt.Errorf("foundry.sync.data_bucket must be set when 'foundry-enrichment-worker' is in tasks")
	}
	if f.Graph.Lease <= 0 {
		// The sweep deletes a step's whole layout a graph lease past its end, once an attempt that lost its job has stopped writing it.
		return fmt.Errorf("foundry.graph.lease must be positive when 'foundry-enrichment-worker' is in tasks")
	}
	if err := f.Enrichment.validate(); err != nil {
		return err
	}
	return nil
}
