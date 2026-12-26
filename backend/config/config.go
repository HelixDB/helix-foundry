// Package config is Foundry's configuration: what its API, services and
// workers read. A host loads it from its own configuration under fixed keys
// (koanf tags, with HELIX_ environment overrides), so the same settings mean
// the same thing in every deployment:
//
//	foundry.*                Foundry           connectors, sync, ontologies, AI, documents, graph, read, ask, enrichment, events, notify, agent, slack
//	billing.autumn.foundry.* Billing           the plan catalog and the checkout return page
//	backend.foundry_read.*   Read              where the API reaches foundry-read
//
// Host is set by the host itself, never loaded. Defaults is every setting's
// default, and Validate checks a process's settings before it starts.
package config

import (
	"encoding/base64"
	"fmt"
	"maps"
	"math"
	"net"
	"net/netip"
	"net/url"
	"regexp"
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
	// and the page checkout returns to.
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

// CompanyResearchConfig bounds company research (api/company_research.go):
// the API's model calls that read a company's website and draft a new
// ontology's goal, at once, on the workspace's model; and, apart from
// those, plan advice (foundry.ontology.plan_advice, AdviseOntologyPlan).
// Each is counted before it is made, and charged what it spent after,
// whatever came of it.
type CompanyResearchConfig struct {
	// PerUserPerHour is how many calls one person makes in an hour:
	// research and goals together, or advice alone.
	PerUserPerHour int `koanf:"per_user_per_hour"`
	// MonthlyUSD is a workspace's monthly budget for them, apart from every
	// other: a call is made only while what the month spent plus the
	// call's worst case fits it.
	MonthlyUSD float64 `koanf:"monthly_usd"`
}

// MonthlyMicros is MonthlyUSD in millionths of a US dollar.
func (r CompanyResearchConfig) MonthlyMicros() int64 { return int64(math.Round(r.MonthlyUSD * 1e6)) }

// validate checks the limits at key, their place in the config.
func (r CompanyResearchConfig) validate(key string) error {
	switch {
	case r.PerUserPerHour < 1:
		return fmt.Errorf("%s.per_user_per_hour must be positive", key)
	case !(r.MonthlyUSD > 0) || math.IsInf(r.MonthlyUSD, 0):
		return fmt.Errorf("%s.monthly_usd must be positive", key)
	}
	return nil
}

// AutomationsConfig drives automations (package automation,
// api/automations.go, the foundry-automation-worker): a person's graph of
// steps Foundry runs as them when its trigger fires. Its Assistant steps are
// the Assistant's turns, run by the foundry-agent-worker (foundry.agent must
// be enabled for them), under a monthly budget and a running cap of
// automations' own, apart from what people's turns spend: an hourly
// automation would otherwise spend the month's Assistant in days, and lock
// people out of it. Off unless enabled: the API refuses automations and the
// worker idles; a standalone install turns it on.
type AutomationsConfig struct {
	Enabled bool `koanf:"enabled"`
	// HTTP is the worker's health listener.
	HTTP ServiceHTTPConfig `koanf:"http"`
	// PollInterval is how often the worker fires schedules due, looks for
	// ended work, and walks runs.
	PollInterval time.Duration `koanf:"poll_interval"`
	// Lease is how long a claimed run stays owned without a renewal, renewed
	// before each step: at least MinAutomationLease, so it outlasts the
	// longest action a step runs.
	Lease time.Duration `koanf:"lease"`
	// MaxAttempts caps the attempts of one run that fail in a row, with none
	// between them that got as far as waiting on a step; RetryBackoff is the
	// wait before the next, doubling.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// Settle is how long after work ended an event trigger counts it: every
	// transaction that ended work before it has committed by then.
	Settle time.Duration `koanf:"settle"`
	// WatchEvery is how often one event trigger looks for ended work;
	// WatchBatch how many look in one tick.
	WatchEvery time.Duration `koanf:"watch_every"`
	WatchBatch int           `koanf:"watch_batch"`
	// MaxPerWorkspace is how many automations a workspace keeps.
	MaxPerWorkspace int `koanf:"max_per_workspace"`
	// RunsPerDay is how many runs a workspace's automations start in any 24
	// hours; past it a trigger's run is recorded skipped, and Run now refused.
	RunsPerDay int `koanf:"runs_per_day"`
	// MonthlyUSD is a workspace's monthly budget for its automations'
	// Assistant steps, reserved as each turn is claimed; MaxUSD caps one
	// step's turn; MaxRunning is how many of those turns run at once.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	MaxUSD     float64 `koanf:"max_usd"`
	MaxRunning int     `koanf:"max_running"`
	// PauseAfterFailures pauses an automation whose runs failed that many
	// times in a row, and emails its owner; FailureBackoff is how long a
	// failed run holds back its automation's next, doubling with each
	// failure in a row, up to a day.
	PauseAfterFailures int           `koanf:"pause_after_failures"`
	FailureBackoff     time.Duration `koanf:"failure_backoff"`
	// StepWait is how long a run waits for an Assistant step's turn before
	// it reads it again.
	StepWait time.Duration `koanf:"step_wait"`
}

// AutomationActionTimeout bounds one action step's call in the
// foundry-automation-worker; MinAutomationLease, the least
// foundry.automations.lease, outlasts it and the writes around it, as the
// worker renews a run's lease before each step.
const (
	AutomationActionTimeout = 2 * time.Minute
	MinAutomationLease      = 2 * AutomationActionTimeout
)

// MaxMicros is one Assistant step's cap, in millionths of a US dollar.
func (a AutomationsConfig) MaxMicros() int64 { return int64(math.Round(a.MaxUSD * 1e6)) }

// MonthlyMicros is a workspace's monthly automations budget, in millionths
// of a US dollar.
func (a AutomationsConfig) MonthlyMicros() int64 { return int64(math.Round(a.MonthlyUSD * 1e6)) }

// validate checks what the API and both workers read: the caps.
func (a AutomationsConfig) validate() error {
	switch {
	case a.MaxPerWorkspace < 1 || a.RunsPerDay < 1 || a.MaxRunning < 1 || a.PauseAfterFailures < 1:
		return fmt.Errorf("foundry.automations max_per_workspace, runs_per_day, max_running and pause_after_failures must be positive")
	case a.MaxUSD <= 0 || a.MonthlyUSD < a.MaxUSD:
		return fmt.Errorf("foundry.automations.max_usd must be positive, and monthly_usd at least it")
	}
	return nil
}

// DashboardsConfig drives dashboards (package dashboard, api/dashboards.go).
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

// WorkflowsConfig drives workflows' runs: an agent's request, every call it
// made with the run's id, and its answer (api/workflows.go).
type WorkflowsConfig struct {
	Assess WorkflowAssessConfig `koanf:"assess"`
}

// WorkflowAssessConfig drives runs' assessments: finishing a run queues one
// while Enabled, and the foundry-ask-worker runs it beside its questions,
// with the ontology agent's Assess on the workspace's question model.
type WorkflowAssessConfig struct {
	// Enabled queues a finished run's assessment; off, none is queued and
	// none can be asked for.
	Enabled bool `koanf:"enabled"`
	// MonthlyUSD is a workspace's monthly budget for assessments, apart
	// from its questions' and loads'. An assessment is skipped once what
	// the month's charged plus MaxUSD would pass it; several workers may
	// each start one at that edge, so it can pass by MaxUSD a worker.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	// MaxUSD is what one attempt is expected to spend at most: the agent
	// fits the run to the model's context, about 100,000 tokens at most.
	MaxUSD float64 `koanf:"max_usd"`
	// PollInterval is how often the worker looks for one due; Lease how
	// long a claimed one stays owned without a renewal.
	PollInterval time.Duration `koanf:"poll_interval"`
	Lease        time.Duration `koanf:"lease"`
	// MaxAttempts caps the attempts at a failure a retry may fix, each
	// RetryBackoff after the last.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
}

// MonthlyMicros is MonthlyUSD in millionths of a US dollar.
func (w WorkflowAssessConfig) MonthlyMicros() int64 { return int64(math.Round(w.MonthlyUSD * 1e6)) }

// MaxMicros is MaxUSD in millionths of a US dollar.
func (w WorkflowAssessConfig) MaxMicros() int64 { return int64(math.Round(w.MaxUSD * 1e6)) }

func (w WorkflowAssessConfig) validate() error {
	switch {
	case w.MonthlyUSD < 0 || w.MaxUSD <= 0:
		return fmt.Errorf("foundry.workflows.assess.monthly_usd must not be negative and max_usd must be positive")
	case w.PollInterval <= 0 || w.RetryBackoff <= 0 || w.MaxAttempts < 1:
		return fmt.Errorf("foundry.workflows.assess poll_interval, retry_backoff and max_attempts must be positive")
	case w.Lease < 30*time.Second:
		// Renewed every third of it; shorter would lapse on a slow renewal.
		return fmt.Errorf("foundry.workflows.assess.lease must be at least 30s")
	}
	return nil
}

// ReviewsConfig drives the review walk's cards beyond the index the graph
// worker keeps of them.
type ReviewsConfig struct {
	Advise ReviewAdviceConfig `koanf:"advise"`
}

// ReviewAdviceConfig drives review advice: the graph worker's advisor
// (workers/foundry-graph-worker review_advice.go) asks the workspace's
// verify model about the cards of a current load the rules leave undecided,
// and the walk shows its pick as unmeasured. Hosted, it advises only on
// Helix's Claude for a workspace on a sold plan; locally, on the install's
// model, unless its .env turns it off. Off by default.
type ReviewAdviceConfig struct {
	Enabled bool `koanf:"enabled"`
	// MonthlyUSD is a workspace's monthly budget for advice, apart from
	// Founder's, questions' and loads'. A batch is sent only while what the
	// month spent plus the batch's worst case fits it; replicas advising
	// loads of one workspace at once can each pass that check, so a month
	// may pass it by a batch's worst case a replica.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	// MaxPerLoad is how many cards one claim of a load sends at most; a
	// load owed again (made current, or new cards indexed) may send more.
	MaxPerLoad int `koanf:"max_per_load"`
	// CardsPerCall is how many cards one call is sent, 1 to 10.
	CardsPerCall int `koanf:"cards_per_call"`
}

// MonthlyMicros is MonthlyUSD in millionths of a US dollar.
func (r ReviewAdviceConfig) MonthlyMicros() int64 { return int64(math.Round(r.MonthlyUSD * 1e6)) }

func (r ReviewAdviceConfig) validate() error {
	switch {
	case r.MonthlyUSD < 0 || math.IsNaN(r.MonthlyUSD):
		return fmt.Errorf("foundry.reviews.advise.monthly_usd must not be negative")
	case r.CardsPerCall < 1 || r.CardsPerCall > 10:
		return fmt.Errorf("foundry.reviews.advise.cards_per_call must be 1 to 10")
	case r.MaxPerLoad < r.CardsPerCall:
		return fmt.Errorf("foundry.reviews.advise.max_per_load must be at least cards_per_call")
	}
	return nil
}

// HealConfig drives the foundry-heal-worker, which audits each ontology's
// current load with the ontology agent's Audit and stores what it finds
// for people to see (foundry_heal_findings), and the API, which says
// whether audits run at all. The worker runs beside the
// foundry-graph-worker, on its sidecar (foundry.graph.agent), reading
// through a read-only proxy of its own. Its settings are checked where it
// runs (Validate).
type HealConfig struct {
	// Enabled is the deployment's switch, off by default: off, no audit
	// runs and no finding is stored, even where the worker is a task.
	Enabled bool `koanf:"enabled"`
	// AddInPlace lets a finding's "Add this link" move the current load in
	// place to the version that adds the link (contract 4.33.0's fold), off
	// by default and only with Enabled. Off, the binary is its rollback
	// floor: no move is pressed, findings carry no state and the card drafts
	// with the agent, while moves already made stay as they are and are read.
	AddInPlace bool `koanf:"add_in_place"`
	// PollInterval is how often the worker looks for loads due an audit.
	PollInterval time.Duration `koanf:"poll_interval"`
	// Every is how long after a load's last complete audit started it is
	// audited again (nightly); a load is audited as it becomes current, too.
	Every time.Duration `koanf:"every"`
	// RetryAfter is how long after an incomplete or failed audit, or one
	// whose worker's lease ran out, the load is audited again.
	RetryAfter time.Duration `koanf:"retry_after"`
	// Lease is how long a run holds its ontology without a renewal: a
	// worker that dies holds it no longer.
	Lease time.Duration `koanf:"lease"`
}

// Validate checks the worker's settings where it runs, once Enabled; the
// foundry-heal-worker checks them as it starts, too.
func (h HealConfig) Validate() error {
	switch {
	case h.PollInterval <= 0 || h.Every <= 0 || h.RetryAfter <= 0:
		return fmt.Errorf("foundry.heal poll_interval, every and retry_after must be positive")
	case h.Lease < 30*time.Second:
		// Renewed every third of it; shorter would lapse on a slow renewal.
		return fmt.Errorf("foundry.heal.lease must be at least 30s")
	}
	return nil
}

// NotifyConfig drives the foundry-notify-worker, which emails people
// through the host's mail (ports.Mail): when an ontology's first draft
// they asked to load when ready has ended, loaded or not, and once, a day
// after they watched the sample draft one, to try Foundry on their own
// data. Its settings are checked where it runs (Validate).
type NotifyConfig struct {
	// SiteURL is the Foundry site's origin, such as
	// https://foundry.helix-db.com, which the emails link into.
	SiteURL string `koanf:"site_url"`
	// PollInterval is how often the worker looks for emails to send, then
	// sends those due.
	PollInterval time.Duration `koanf:"poll_interval"`
	// FollowUpAfter is how long after the sample's run its follow-up goes.
	// FollowUpWindow is how long after it the follow-up still may: a run
	// that ended longer ago gets none, so a first deploy emails no one about
	// old runs. It bounds, as well, how long a first draft's email waits for
	// its load to end.
	FollowUpAfter  time.Duration `koanf:"follow_up_after"`
	FollowUpWindow time.Duration `koanf:"follow_up_window"`
	// MaxAttempts is how many times an email is tried before it fails.
	MaxAttempts int `koanf:"max_attempts"`
}

// Validate checks the worker's settings where it runs; the
// foundry-notify-worker checks them as it starts, too.
func (n NotifyConfig) Validate() error {
	switch {
	case n.PollInterval <= 0 || n.MaxAttempts < 1:
		return fmt.Errorf("foundry.notify poll_interval and max_attempts must be positive")
	case n.FollowUpAfter <= 0 || n.FollowUpWindow <= n.FollowUpAfter:
		return fmt.Errorf("foundry.notify.follow_up_after must be positive, and follow_up_window longer than it")
	case n.SiteURL == "":
		return fmt.Errorf("foundry.notify.site_url must be set when 'foundry-notify-worker' is in tasks: the Foundry site's origin, such as https://foundry.helix-db.com")
	}
	switch origin, err := validatedApplicationOrigin(n.SiteURL); {
	case err != nil:
		return fmt.Errorf("foundry.notify.site_url: %w", err)
	case origin != n.SiteURL:
		return fmt.Errorf("foundry.notify.site_url %q must be an origin, such as https://foundry.helix-db.com, with no path", n.SiteURL)
	}
	return nil
}

// RemindersConfig drives the reminders a person asks for on Foundry's
// landing page, from a phone, to try Foundry on a computer
// (foundry_reminders, package reminder): the API takes them from the
// foundry-events door, for the site, and the foundry-notify-worker sends
// them on ports.TopicFoundryReminder. Every part reads it, so Config.Validate
// checks it everywhere.
type RemindersConfig struct {
	// SecretSHA256 is the lowercase hex SHA-256 of the secret the site sends
	// the door as its bearer (the site's FOUNDRY_REMINDERS_SECRET), so no
	// part of Foundry holds the secret itself. Empty, Foundry takes no new
	// reminder (FAILED_PRECONDITION, the door's 404); those already
	// scheduled are still sent.
	SecretSHA256 string `koanf:"secret_sha256"`
	// MaxNewPerHour is about how many addresses may start a schedule in an
	// hour, across the deployment: past it a request is refused
	// RESOURCE_EXHAUSTED. It bounds what a flood past the site's bot check
	// could send. Asking again while a schedule runs counts nothing.
	MaxNewPerHour int `koanf:"max_new_per_hour"`
	// MaxNewPerClientPerHour is how many schedules one client (the site's
	// key for a visitor's network address) may start in an hour: past it
	// its request is refused RESOURCE_EXHAUSTED, so one visitor can't spend
	// the hour's cap. It counts the addresses that client started or
	// started again within the hour.
	MaxNewPerClientPerHour int `koanf:"max_new_per_client_per_hour"`
	// GapDays are the days from each reminder to the next: the schedule
	// sends len(GapDays)+1 reminders in all, the first at the next weekday
	// 09:00 in the person's zone, each later one at the first weekday 09:00
	// on or after its gap (reminder.After).
	GapDays []int `koanf:"gap_days"`
	// MinGapDays is the least time, in days, from an address's last
	// reminder to the first of a new schedule it asks for once one ended or
	// stopped: however often it asks, an address gets at most one reminder
	// in that many days.
	MinGapDays int `koanf:"min_gap_days"`
}

// maxReminderGapDays bounds each gap: a reminder a year off reminds no one.
const maxReminderGapDays = 365

// Validate checks the reminders' settings.
func (r RemindersConfig) Validate() error {
	if r.SecretSHA256 != "" && (len(r.SecretSHA256) != 64 ||
		strings.IndexFunc(r.SecretSHA256, func(c rune) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') }) >= 0) {
		return fmt.Errorf("foundry.reminders.secret_sha256 must be the lowercase hex SHA-256 of the site's secret (64 characters), or empty")
	}
	switch {
	case r.MaxNewPerHour < 1:
		return fmt.Errorf("foundry.reminders.max_new_per_hour must be positive")
	case r.MaxNewPerClientPerHour < 1 || r.MaxNewPerClientPerHour > r.MaxNewPerHour:
		return fmt.Errorf("foundry.reminders.max_new_per_client_per_hour must be 1 to max_new_per_hour")
	case r.MinGapDays < 1 || r.MinGapDays > maxReminderGapDays:
		return fmt.Errorf("foundry.reminders.min_gap_days must be 1 to %d", maxReminderGapDays)
	case len(r.GapDays) > 10:
		return fmt.Errorf("foundry.reminders.gap_days holds at most 10 gaps, for 11 reminders")
	}
	for _, days := range r.GapDays {
		if days < 1 || days > maxReminderGapDays {
			return fmt.Errorf("foundry.reminders.gap_days must each be 1 to %d days, not %d", maxReminderGapDays, days)
		}
	}
	return nil
}

// EnrichmentProvider is who the foundry-enrichment-worker looks people
// up with.
type EnrichmentProvider string

const (
	// EnrichmentContextDev calls context.dev with api_key.
	EnrichmentContextDev EnrichmentProvider = "contextdev"
	// EnrichmentFake answers in process, from the clue's text: no
	// person's data leaves Helix.
	EnrichmentFake EnrichmentProvider = "fake"
)

// EnrichmentConfig drives People enrichment: a load whose version
// enriches a type looks its people up while the job is parked at
// provisioning, and the foundry-enrichment-worker, the only holder of the
// provider's key, makes the calls.
type EnrichmentConfig struct {
	HTTP ServiceHTTPConfig `koanf:"http"`
	// Enabled is the deployment's switch, not the users': off, loads make
	// no calls and apply the profiles earlier loads found. A deployment sets
	// it only where it runs the worker.
	Enabled  bool               `koanf:"enabled"`
	Provider EnrichmentProvider `koanf:"provider"`
	// BaseURL is context.dev's API root; APIKey its key, which only the
	// worker's process should hold.
	BaseURL string `koanf:"base_url"`
	APIKey  string `koanf:"api_key"`
	// MinScore is the least match score the accept gate takes.
	MinScore int `koanf:"min_score"`
	// Concurrency is the calls a replica makes at once before any 429.
	Concurrency int `koanf:"concurrency"`
	// MaxRunning is how many steps run at once, at most one per workspace.
	MaxRunning int `koanf:"max_running"`
	// ClaimWait is how long a queued step waits for a worker; LoadWait how
	// long a claimed one calls; Grace how long past LoadWait the load waits
	// for it to publish.
	ClaimWait time.Duration `koanf:"claim_wait"`
	LoadWait  time.Duration `koanf:"load_wait"`
	Grace     time.Duration `koanf:"grace"`
	// MonthlyCreditsMax is the most an owner may set as a workspace's
	// monthly cap; GlobalMonthlyCredits Helix's across workspaces.
	MonthlyCreditsMax    int64 `koanf:"monthly_credits_max"`
	GlobalMonthlyCredits int64 `koanf:"global_monthly_credits"`
	// RawRetentionDays keeps the raw calls; NotFoundDays is how long a
	// person not found is not looked up again.
	RawRetentionDays int `koanf:"raw_retention_days"`
	NotFoundDays     int `koanf:"not_found_days"`
	// PollInterval is how often the worker claims and sweeps; Lease how long
	// a claimed step stays its own without a renewal.
	PollInterval time.Duration `koanf:"poll_interval"`
	Lease        time.Duration `koanf:"lease"`
	// MaxPeople is the most people the graph worker plans for one load's
	// step: it holds enrichment.PersonBytes (49) of memory per person, so
	// 2,000,000 people take about 90 MB live (220 MB peak RSS measured) of
	// its container's 512Mi. A load with more fails its step and goes on
	// with the newest profiles.
	MaxPeople int `koanf:"max_people"`
}

// EnrichmentCallTimeout bounds one context.dev call; the request asks
// context.dev to give up 10s sooner.
const EnrichmentCallTimeout = 30 * time.Second

func (e EnrichmentConfig) validate() error {
	switch {
	case e.HTTP.Listen == "":
		return fmt.Errorf("foundry.enrichment.http.listen must be set when 'foundry-enrichment-worker' is in tasks")
	case e.Provider != EnrichmentContextDev && e.Provider != EnrichmentFake:
		return fmt.Errorf("foundry.enrichment.provider is %q; it must be contextdev or fake", e.Provider)
	case e.Provider == EnrichmentContextDev && (e.APIKey == "" || e.BaseURL == ""):
		return fmt.Errorf("foundry.enrichment api_key and base_url must be set for the contextdev provider")
	case e.MinScore < 0 || e.MinScore > 100:
		return fmt.Errorf("foundry.enrichment.min_score must be 0 to 100")
	case e.Concurrency < 4 || e.MaxRunning < 1:
		return fmt.Errorf("foundry.enrichment concurrency must be at least 4 and max_running at least 1")
	case e.ClaimWait <= 0 || e.LoadWait <= 0 || e.Grace <= 0 || e.PollInterval <= 0:
		return fmt.Errorf("foundry.enrichment claim_wait, load_wait, grace and poll_interval must be positive")
	case e.Lease < 2*EnrichmentCallTimeout:
		// Calls stop a call's timeout before the lease could lapse; the rest is the time between renewals.
		return fmt.Errorf("foundry.enrichment.lease %s must be at least twice a call's timeout (%s)", e.Lease, EnrichmentCallTimeout)
	case e.MonthlyCreditsMax < 1 || e.GlobalMonthlyCredits < e.MonthlyCreditsMax:
		return fmt.Errorf("foundry.enrichment monthly_credits_max must be positive and global_monthly_credits at least it")
	case e.RawRetentionDays < 1 || e.NotFoundDays < 1:
		return fmt.Errorf("foundry.enrichment raw_retention_days and not_found_days must be positive")
	}
	return nil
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

// DocumentsConfig bounds the documents a workspace uploads. The bytes go
// straight to foundry.sync.data_bucket through a presigned PUT.
type DocumentsConfig struct {
	// MaxBytes caps one text document (Markdown, MDX, plain text),
	// MaxTableBytes one table file and MaxPDFBytes one PDF (MaxBytesFor),
	// checked when it is created and again against the object S3 holds;
	// :content and :bytes return a document whole up to its cap. Extraction
	// reads at most MaxBytes of text. Each is at most MaxDocumentBytes.
	MaxBytes      int64 `koanf:"max_bytes"`
	MaxTableBytes int64 `koanf:"max_table_bytes"`
	MaxPDFBytes   int64 `koanf:"max_pdf_bytes"`
	// MediaTypes are the Content-Types accepted, of those Foundry stores
	// (model.FoundryMediaType); every one by default.
	MediaTypes []model.FoundryMediaType `koanf:"media_types"`
	// MaxPerWorkspace caps a workspace's uploads: those uploaded, and those
	// waiting for their bytes for less than UploadTTL (an older one was
	// abandoned). A connector's documents take no place in it.
	MaxPerWorkspace int `koanf:"max_per_workspace"`
	// MaxPerStream caps the documents a connector keeps of one stream: a
	// full read keeps the newest MaxPerStream at the source, 1 to
	// MaxDocumentsPerStream.
	MaxPerStream int `koanf:"max_per_stream"`
	// UploadTTL is how long a presigned PUT stays valid.
	UploadTTL time.Duration        `koanf:"upload_ttl"`
	Worker    DocumentWorkerConfig `koanf:"worker"`
	DeepRead  DeepReadConfig       `koanf:"deep_read"`
}

// DeepReadConfig drives deep reads: a scanned PDF (its standard read found
// no text) read again, when an owner or admin asks, by the workspace's own
// model from its pages' images (document/read DeepPDFs), in the document
// worker. Off by default.
type DeepReadConfig struct {
	Enabled bool `koanf:"enabled"`
	// MonthlyUSD is a workspace's monthly budget for deep reads, apart from
	// every other task's: a read is queued only while what the month's
	// reads spent, what the live ones hold back and its own worst case fit
	// it.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	// Concurrency is how many pages of one read are read at once.
	Concurrency int `koanf:"concurrency"`
	// MaxPageOutputTokens is the most a page's call may write, and the
	// worst case a page reserves.
	MaxPageOutputTokens int `koanf:"max_page_output_tokens"`
	// Timeout bounds one deep read, in place of worker.timeout.
	Timeout time.Duration `koanf:"timeout"`
}

// MonthlyMicros is MonthlyUSD in millionths of a US dollar.
func (r DeepReadConfig) MonthlyMicros() int64 { return int64(math.Round(r.MonthlyUSD * 1e6)) }

func (r DeepReadConfig) validate() error {
	switch {
	case r.MonthlyUSD < 0 || math.IsNaN(r.MonthlyUSD):
		return fmt.Errorf("foundry.documents.deep_read.monthly_usd must not be negative")
	case r.Concurrency < 1 || r.Concurrency > 16:
		return fmt.Errorf("foundry.documents.deep_read.concurrency must be 1 to 16")
	case r.MaxPageOutputTokens < 256 || r.MaxPageOutputTokens > 16_384:
		return fmt.Errorf("foundry.documents.deep_read.max_page_output_tokens must be 256 to 16384")
	case r.Timeout <= 0:
		return fmt.Errorf("foundry.documents.deep_read.timeout must be positive")
	}
	return nil
}

// MaxBytesFor is the cap on a document of mediaType, by how ontologies read
// it; 0 for a type Foundry does not store.
func (d DocumentsConfig) MaxBytesFor(mediaType model.FoundryMediaType) int64 {
	switch mediaType.ReadKind() {
	case model.FoundryReadText:
		return d.MaxBytes
	case model.FoundryReadTable:
		return d.MaxTableBytes
	case model.FoundryReadPDF:
		return d.MaxPDFBytes
	}
	return 0
}

// DocumentWorkerConfig drives the foundry-document-worker, a second
// task of the foundry-sync-worker role, which reads each table file and PDF
// once, when its upload completes (document/read). It has
// no HTTP listener of its own: the pod's is the sync worker's.
type DocumentWorkerConfig struct {
	PollInterval time.Duration `koanf:"poll_interval"`
	// Lease is how long a claimed read stays the worker's without a
	// renewal; a read whose claims lapse three times in a row fails.
	Lease time.Duration `koanf:"lease"`
	// Timeout bounds one read.
	Timeout time.Duration `koanf:"timeout"`
	// MaxPages is the most pages a PDF may have to be read; a longer one
	// fails as too_large before any page is read.
	MaxPages int `koanf:"max_pages"`
	// RetryBackoff is the least a read waits after a failure that is not the
	// file's, such as storage's; it waits as long as it has existed, up to
	// six hours.
	RetryBackoff time.Duration `koanf:"retry_backoff"`
}

// GraphConfig drives the foundry-graph-worker, which loads Foundry
// ontologies' databases with the ontology agent sidecar: a load ingests the
// tables of an approved version, then extracts the documents, writing through
// a per-attempt proxy to the ontology's tenant; a delete removes an old load.
type GraphConfig struct {
	HTTP         ServiceHTTPConfig `koanf:"http"`
	PollInterval time.Duration     `koanf:"poll_interval"`
	// Lease is how long a claimed job stays owned without a renewal. An
	// attempt with no renewal for Lease less HelixTimeoutSecs stops writing,
	// so it must be at least twice HelixTimeoutSecs.
	Lease time.Duration `koanf:"lease"`
	// Concurrency is how many jobs one worker runs at once, of different
	// ontologies; its sidecar's --max-concurrent-turns leaves room for them
	// beside the drafts, and its work volume holds Concurrency times
	// Agent.MaxWorkBytes. A deployment that runs a worker per pod keeps 1 and
	// runs more jobs with more replicas.
	Concurrency int `koanf:"concurrency"`
	// Timeout bounds one attempt: downloads, Ingest and Extract.
	Timeout time.Duration `koanf:"timeout"`
	// MaxAttempts caps a job's attempts at a failure a retry may fix; the
	// agent's internal error (INTERNAL) gets at most
	// ontologyagent.InternalAttempts. An attempt that reaches Timeout after
	// writing a new chunk doesn't count.
	MaxAttempts int `koanf:"max_attempts"`
	// RetryBackoff is the first retry's wait, doubling after. It must exceed
	// twice the agent's Helix timeout, so a write that timed out has settled.
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// ShutdownDrain is how long a stopping worker lets the agent's stream end
	// by itself before cancelling it; it must fit the pod's grace period.
	ShutdownDrain time.Duration `koanf:"shutdown_drain"`
	// Agent is the sidecar: its gRPC address and the volume it reads.
	Agent GraphAgentConfig `koanf:"agent"`
	// HelixTimeoutSecs is how long the agent waits for one Helix request.
	HelixTimeoutSecs int `koanf:"helix_timeout_secs"`
	// ChunkRows is the most rows one Ingest write holds.
	ChunkRows int `koanf:"chunk_rows"`
	// DocumentsInFlight is how many documents Extract works on at once.
	DocumentsInFlight int `koanf:"documents_in_flight"`
	// MaxJobUSD caps one job's model spend; MonthlyUSD a workspace's per
	// calendar month, across its ontologies, checked before work is queued
	// and when it runs (MonthBudget). Work no person started stops MaxJobUSD
	// short of MonthlyUSD, which must be above it.
	MaxJobUSD  float64 `koanf:"max_job_usd"`
	MonthlyUSD float64 `koanf:"monthly_usd"`
	// Apply makes a refresh bring the current load up to date in place,
	// writing only what changed; off, every refresh builds a new load.
	Apply bool `koanf:"apply"`
	// RemapInPlace lets a subgraph reload (ReloadFoundryLoad with a
	// version_id) move the current load in place to the ontology's current
	// version, when that differs from the load's only inside the subgraphs
	// reloaded (engine contract 4.50.0's remap;
	// HELIX_FOUNDRY__GRAPH__REMAP_IN_PLACE). Off by default: a person loads
	// the new version in full. It needs foundry.ontology.split_subgraphs,
	// which every subgraph reload does.
	RemapInPlace bool `koanf:"remap_in_place"`
	// RebuildEvery is how long a load is applied to before an apply that
	// brings it up to date queues a full load of the same snapshots, which is
	// compared with it: drift is what applies left unlike a fresh load.
	RebuildEvery time.Duration `koanf:"rebuild_every"`
	// RetainLoads is how many loads an ontology keeps: the current one; when
	// it is at least 2, one ready or partial load to roll back to that holds
	// no purged People enrichment profiles (at the end of the job that made a
	// new load current, the one it replaced; at any other job's end, the
	// newest); and the newest ready, partial or failed others. Older ones are
	// deleted.
	RetainLoads int `koanf:"retain_loads"`
	// DeleteBatch is the most nodes or edges one request of a load's delete
	// removes, 1 to 5,000.
	DeleteBatch int `koanf:"delete_batch"`
	// LoadRateLimit is the gateway rate limit an ontology's database gets
	// while an attempt writes it, where its plan's is lower. Zero turns it off.
	LoadRateLimit GraphLoadRateLimit `koanf:"load_rate_limit"`
}

// GraphLoadRateLimit is a load's rate limit: both numbers set, or
// neither (off).
type GraphLoadRateLimit struct {
	RequestsPerSecond uint64 `koanf:"requests_per_second"`
	Burst             uint64 `koanf:"burst"`
}

// Enabled reports whether loads lift their database's rate limit.
func (l GraphLoadRateLimit) Enabled() bool { return l.RequestsPerSecond > 0 }

func (l GraphLoadRateLimit) validate() error {
	if (l.RequestsPerSecond == 0) != (l.Burst == 0) || l.RequestsPerSecond > math.MaxUint32 || l.Burst > math.MaxUint32 {
		return fmt.Errorf("foundry.graph.load_rate_limit requests_per_second and burst must both be set, up to %d, or both be 0 (off)", uint32(math.MaxUint32))
	}
	return nil
}

// AskConfig drives questions over a load: the backend checks a
// workspace's limits when one is asked, and the foundry-ask-worker runs them
// with the ontology agent sidecar's read-only Ask, through a per-question
// read-only proxy to the ontology's tenant.
type AskConfig struct {
	HTTP         ServiceHTTPConfig `koanf:"http"`
	PollInterval time.Duration     `koanf:"poll_interval"`
	// Lease is how long a claimed question stays owned without a renewal.
	Lease time.Duration `koanf:"lease"`
	// Concurrency is how many questions one worker runs at once; the
	// sidecar's --max-concurrent-asks matches it.
	Concurrency int `koanf:"concurrency"`
	// MaxAttempts caps a question's attempts at a failure a retry may fix;
	// the agent's internal error (INTERNAL) gets at most
	// ontologyagent.InternalAttempts.
	MaxAttempts int `koanf:"max_attempts"`
	// RetryBackoff is the wait before a failed attempt's retry.
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// Defer is how long a question held back by its workspace's running
	// questions or their reservations waits before it is tried again.
	Defer time.Duration `koanf:"defer"`
	// Agent is the sidecar's gRPC address.
	Agent AskAgentConfig `koanf:"agent"`
	// HelixTimeoutSecs is how long the agent waits for one Helix request
	// (the agent's helix.timeout_secs). A read of the graph may make several.
	HelixTimeoutSecs int `koanf:"helix_timeout_secs"`
	// MaxUSD, MaxSteps and MaxWallSecs cap one question.
	MaxUSD      float64 `koanf:"max_usd"`
	MaxSteps    int     `koanf:"max_steps"`
	MaxWallSecs int     `koanf:"max_wall_secs"`
	// MaxReads caps the reads of the graph one question makes (the agent's
	// limits.max_reads, contract 4.39.0): each call of a tool that reads the
	// graph counts one (find_entities, get_entity, query, helix_query and the
	// others; search_sections and read_section don't count), so a question
	// answers in a few reads rather than reading around it.
	MaxReads int `koanf:"max_reads"`
	// ReadWallMS and ReadScanEntities cap each read of the graph a question
	// makes (the agent's limits.read: wall_ms and scan_entities), and each
	// read foundry-read serves (ReadFoundryGraph: the MCP's read_graph,
	// dashboards, the site; its budget's wall_ms and scan_entities): its wall
	// time, in milliseconds, at most MaxWallSecs; and the matches a query may
	// read into memory before it is too broad. A read stopped at one fails
	// its step with an error naming the field and its value, and the agent
	// reads narrower or says it can't answer. The defaults are the agent's
	// own, 5,000 ms and 20,000 matches. Each Helix request of a read still
	// ends at HelixTimeoutSecs, so a wall time past it helps only reads of
	// several requests. A helix_query read runs inside Helix, past both: only
	// HelixTimeoutSecs and MaxWallSecs bound it.
	ReadWallMS       int `koanf:"read_wall_ms"`
	ReadScanEntities int `koanf:"read_scan_entities"`
	// MonthlyUSD is a workspace's monthly budget for questions, separate
	// from foundry.graph.monthly_usd; MaxRunning and PerHour bound its
	// questions at once and asked in an hour.
	MonthlyUSD float64 `koanf:"monthly_usd"`
	MaxRunning int     `koanf:"max_running"`
	PerHour    int     `koanf:"per_hour"`
	// GranteeMonthlyUSD and GranteePerHour bound one grantee of a workspace's
	// source grants (a member, or an agent's key) within those, so one of them
	// can't spend the workspace's questions.
	GranteeMonthlyUSD float64 `koanf:"grantee_monthly_usd"`
	GranteePerHour    int     `koanf:"grantee_per_hour"`
}

// AskAgentConfig is the ontology agent sidecar of the ask worker.
type AskAgentConfig struct {
	Addr string `koanf:"addr"`
}

// AskReadyWait is how long a question's attempt waits for a sidecar still
// starting, before the agent's wall-time cap starts.
const AskReadyWait = 30 * time.Second

// AskWallSecsLimit bounds foundry.ask.max_wall_secs from above: the agent
// prices each step as read from the prompt cache, whose entries live five
// minutes, so it refuses a question allowed that long or longer.
const AskWallSecsLimit = 300

// AskAttemptMargin is what a question's attempt allows beyond the agent's
// wall-time cap: building the request, and the call's tail.
const AskAttemptMargin = 30 * time.Second

// AttemptTimeout bounds one attempt of a question: AskReadyWait for the
// sidecar, then the agent's wall-time cap, MaxWallSecs, which starts with the
// call, and AskAttemptMargin after it, so an agent that stops at its cap is
// never cut off first, however long its sidecar took to come up. The
// question's lease is renewed while the attempt runs, and its boost and proxy
// token last as long as the attempt, so none of them bounds it.
func (a AskConfig) AttemptTimeout() time.Duration {
	return AskReadyWait + time.Duration(a.MaxWallSecs)*time.Second + AskAttemptMargin
}

// MaxMicros is a question's cap, MaxUSD, in millionths of a US dollar.
func (a AskConfig) MaxMicros() int64 { return int64(math.Round(a.MaxUSD * 1e6)) }

// MonthlyMicros is a workspace's monthly budget, MonthlyUSD, in millionths
// of a US dollar.
func (a AskConfig) MonthlyMicros() int64 { return int64(math.Round(a.MonthlyUSD * 1e6)) }

// GranteeMonthlyMicros is one grantee's monthly budget, GranteeMonthlyUSD, in
// millionths of a US dollar.
func (a AskConfig) GranteeMonthlyMicros() int64 { return int64(math.Round(a.GranteeMonthlyUSD * 1e6)) }

func (a AskConfig) validate() error {
	switch {
	case a.MaxUSD <= 0 || a.MaxSteps < 1 || a.MaxWallSecs < 1 || a.MaxReads < 1:
		return fmt.Errorf("foundry.ask max_usd, max_steps, max_wall_secs and max_reads must be positive")
	case a.MaxWallSecs >= AskWallSecsLimit:
		return fmt.Errorf("foundry.ask.max_wall_secs must be under %d, which the agent refuses", AskWallSecsLimit)
	case a.ReadWallMS < 1 || a.ReadScanEntities < 1:
		return fmt.Errorf("foundry.ask read_wall_ms and read_scan_entities must be positive")
	case a.ReadWallMS > a.MaxWallSecs*1000:
		return fmt.Errorf("foundry.ask.read_wall_ms (%d) must be at most max_wall_secs (%ds) in milliseconds: the agent refuses a read that may outlast its question",
			a.ReadWallMS, a.MaxWallSecs)
	case a.MonthlyUSD < a.MaxUSD:
		return fmt.Errorf("foundry.ask.monthly_usd must be at least max_usd")
	case a.MaxRunning < 1 || a.PerHour < 1:
		return fmt.Errorf("foundry.ask max_running and per_hour must be positive")
	case a.GranteeMonthlyUSD < a.MaxUSD:
		return fmt.Errorf("foundry.ask.grantee_monthly_usd must be at least max_usd")
	case a.GranteePerHour < 1:
		return fmt.Errorf("foundry.ask.grantee_per_hour must be positive")
	}
	return nil
}

// AssistantConfig is the Assistant (foundry.agent): Foundry's own agent,
// which a person talks to in the site and which prepares actions they run
// with a click. The foundry-agent-worker runs its turns on the workspace's
// model provider (the ask model) and Foundry's tools, under budgets of its
// own, apart from questions'. Off unless enabled: hosted, sends are refused
// and the worker idles; a standalone install turns it on.
type AssistantConfig struct {
	Enabled bool `koanf:"enabled"`
	// HTTP is the worker's health listener.
	HTTP         ServiceHTTPConfig `koanf:"http"`
	PollInterval time.Duration     `koanf:"poll_interval"`
	// Lease is how long a claimed turn stays owned without a renewal.
	Lease time.Duration `koanf:"lease"`
	// Concurrency is how many turns one worker runs at once.
	Concurrency int `koanf:"concurrency"`
	// MaxAttempts caps a turn's attempts; a turn that stopped resumes from
	// what its transcript committed.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// Defer is how long a turn held back by its workspace's running turns or
	// their reservations waits before it is tried again.
	Defer time.Duration `koanf:"defer"`
	// MaxUSD, MaxSteps and MaxWallSecs cap one turn: its spend, model calls
	// and time.
	MaxUSD      float64 `koanf:"max_usd"`
	MaxSteps    int     `koanf:"max_steps"`
	MaxWallSecs int     `koanf:"max_wall_secs"`
	// PerHour is how many messages one user may send in an hour;
	// MonthlyUSD a workspace's monthly budget, reserved as each turn is
	// claimed; MaxRunning its turns at once.
	PerHour    int     `koanf:"per_hour"`
	MonthlyUSD float64 `koanf:"monthly_usd"`
	MaxRunning int     `koanf:"max_running"`
	// ContextTokens is about how much of the transcript a call sends: the
	// oldest turns past it are left out (the first message stays).
	ContextTokens int `koanf:"context_tokens"`
	// MaxPendingActions is how many prepared actions a thread may wait on
	// its person for at once.
	MaxPendingActions int `koanf:"max_pending_actions"`
}

// MaxMicros is a turn's cap, MaxUSD, in millionths of a US dollar.
func (a AssistantConfig) MaxMicros() int64 { return int64(math.Round(a.MaxUSD * 1e6)) }

// MonthlyMicros is a workspace's monthly budget, in millionths of a US dollar.
func (a AssistantConfig) MonthlyMicros() int64 { return int64(math.Round(a.MonthlyUSD * 1e6)) }

// AttemptTimeout bounds one attempt of a turn: its wall time and a minute
// for its last tool call and settling.
func (a AssistantConfig) AttemptTimeout() time.Duration {
	return time.Duration(a.MaxWallSecs)*time.Second + time.Minute
}

func (a AssistantConfig) validate() error {
	switch {
	case a.MaxUSD <= 0 || a.MaxSteps < 1 || a.MaxWallSecs < 1:
		return fmt.Errorf("foundry.agent max_usd, max_steps and max_wall_secs must be positive")
	case a.MonthlyUSD < a.MaxUSD:
		return fmt.Errorf("foundry.agent.monthly_usd must be at least max_usd")
	case a.PerHour < 1 || a.MaxRunning < 1 || a.MaxPendingActions < 1:
		return fmt.Errorf("foundry.agent per_hour, max_running and max_pending_actions must be positive")
	case a.ContextTokens < 8000:
		return fmt.Errorf("foundry.agent.context_tokens must be at least 8000")
	}
	return nil
}

// SlackUserSearch is foundry.slack.user_search: the Slack Web API method
// Founder searches Slack with as each member (package slack's SearchAPI, by
// its method's name), or off. A member's sign-in is to the method in force
// when they connected, so changing it has them connect again.
type SlackUserSearch string

const (
	// SlackUserSearchOff offers no member a Slack sign-in.
	SlackUserSearchOff SlackUserSearch = ""
	// SlackUserSearchLegacy is search.messages, which any app may call.
	SlackUserSearchLegacy SlackUserSearch = "search.messages"
	// SlackUserSearchRealtime is assistant.search.context, Slack's Real-time
	// Search, which only an app Slack lists in its Marketplace may call.
	SlackUserSearchRealtime SlackUserSearch = "assistant.search.context"
)

// SlackConfig is Helix's own Slack app, Helix Foundry (foundry.slack),
// which brings the Assistant (foundry.agent) to Slack: owners and admins
// install it into their Slack workspace by OAuth, people link their Slack
// accounts to their Foundry ones, and the foundry-slack-worker turns their
// mentions and direct messages into the Assistant's turns and posts what
// those say. Slack reaches it through the foundry-events door
// (EventsEndpointConfig.Slack), which holds no secret: the API verifies
// every request with SigningSecret.
//
// Off unless enabled: the door answers Slack's routes not found, the API
// refuses its methods and the worker idles. Who reads what: the API and the
// worker need the app's identity and secrets (hosted; Validate), the worker
// its own settings, and the door only Enabled and Relay.Enabled.
type SlackConfig struct {
	Enabled bool `koanf:"enabled"`
	// InstallAllowlist is the Foundry workspaces that may add the app, until
	// Slack authorizes its commercial distribution; empty lets every
	// workspace (InstallAllowed).
	InstallAllowlist []string `koanf:"install_allowlist"`
	// ClientID and AppID name the stamp's Slack app; they are not secret.
	ClientID string `koanf:"client_id"`
	AppID    string `koanf:"app_id"`
	// ClientSecret exchanges an install's code for its bot token and
	// uninstalls it; SigningSecret verifies Slack's requests. Both are
	// secrets (HELIX_FOUNDRY__SLACK__CLIENT_SECRET,
	// HELIX_FOUNDRY__SLACK__SIGNING_SECRET), held by a hosted deployment
	// only: a standalone install reaches Slack through Helix's relay.
	ClientSecret  string `koanf:"client_secret"`
	SigningSecret string `koanf:"signing_secret"`
	// SiteURL is the Foundry site's origin, such as
	// https://foundry.helix-db.com: Slack returns an install to its
	// /slack/installed, link prompts open its /slack/link, and only links
	// under it show as links in Slack.
	SiteURL string `koanf:"site_url"`
	// HTTP is the worker's health listener.
	HTTP ServiceHTTPConfig `koanf:"http"`
	// PollInterval is how often the worker claims Slack's messages and
	// reads the turns it follows.
	PollInterval time.Duration `koanf:"poll_interval"`
	// Lease is how long a claimed message or followed turn stays the
	// worker's without a renewal; a follow renews it on every read, a
	// message's claim never: at least MinSlackLease.
	Lease time.Duration `koanf:"lease"`
	// Concurrency is how many messages and follows one worker handles at
	// once.
	Concurrency int `koanf:"concurrency"`
	// MaxAttempts caps a message's attempts to start its turn;
	// RetryBackoff is the wait before the next, doubling.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// APIShare is the share of each of Slack's rate limits (per app, Slack
	// workspace and method) one worker uses: 1 over the worker's replicas.
	APIShare float64 `koanf:"api_share"`
	// BusyWait is how long a message waits on a thread whose turn is still
	// running before it is turned away: at least a turn's attempt
	// (AssistantConfig.AttemptTimeout).
	BusyWait time.Duration `koanf:"busy_wait"`
	// Retention is how long Slack's data stays.
	Retention SlackRetentionConfig `koanf:"retention"`
	// Feed is the Slack data connector on the app's install, and Follow the
	// bot's answers to replies that don't mention it. Either one makes the
	// app read channel messages (ReadsHistory). Both are off on hosted until
	// Slack confirms in writing that the app may keep copies of them.
	Feed   SlackFeedConfig   `koanf:"feed"`
	Follow SlackFollowConfig `koanf:"follow"`
	// Backfill paces the worker's reads of a feed's history from Slack.
	Backfill SlackBackfillConfig `koanf:"backfill"`
	// Relay bounds what hosted holds of a relayed install's feed until the
	// install takes it.
	Relay SlackRelayConfig `koanf:"relay"`
	// Bot bounds an install's shared bot (bot mode).
	Bot SlackBotConfig `koanf:"bot"`
	// UserSearch lets each workspace member connect their own Slack account
	// to the install so Founder can search Slack as them, live, in their own
	// threads (foundry.slack.user_search), and names the Slack method it
	// searches with (slack.SearchAPI): off by default; a hosted
	// deployment's only: a standalone install's Slack is Helix's relay.
	UserSearch SlackUserSearch `koanf:"user_search"`
}

// SlackBotConfig bounds an install's shared bot, which a whole Slack
// workspace talks to as one principal (foundry.slack.bot).
type SlackBotConfig struct {
	// PerHour is how many messages the bot may send Founder in an hour, in
	// place of foundry.agent.per_hour, which bounds one person.
	PerHour int `koanf:"per_hour"`
	// PerUserPerHour is how many of them one Slack user may ask in an hour.
	PerUserPerHour int `koanf:"per_user_per_hour"`
	// ProposalTTL is how long an action the bot proposes waits for an owner
	// or admin to run it: at most MaxSlackThreadRetention, the longest its
	// thread is kept.
	ProposalTTL time.Duration `koanf:"proposal_ttl"`
}

// ReadsHistory reports whether the app reads channel messages, as the
// feed or the bot's follow-ups need: only then does it ask Slack for
// history scopes and message events.
func (s SlackConfig) ReadsHistory() bool {
	return s.Feed.Enabled || s.Follow.Enabled
}

// SlackFeedConfig is the Slack data connector whose credential is the
// app's install (foundry.slack.feed): Slack's events about the channels the
// bot is in are buffered (foundry_slack_feed), folded into a mirror of each
// channel-day, and synced from it into the connector's rows and documents.
type SlackFeedConfig struct {
	Enabled bool `koanf:"enabled"`
	// Spacing is how long after a buffer's first waiting row its connector
	// syncs, so a burst syncs once.
	Spacing time.Duration `koanf:"spacing"`
	// ReadBudget bounds one fold of the buffer; past it the connector syncs
	// again at once.
	ReadBudget SlackFeedReadBudget `koanf:"read_budget"`
	// MaxBufferedRows is how many rows may wait to be folded per connector;
	// past it a batch is recorded as a gap, for the backfill to read again.
	MaxBufferedRows int `koanf:"max_buffered_rows"`
	// BackendInFlight is how many channel messages one API replica takes
	// at once; past it it refuses at once rather than wait, so mentions and
	// clicks keep their database connections: at most
	// MaxSlackFeedBackendInFlight.
	BackendInFlight int `koanf:"backend_in_flight"`
	// DirectoryEvery is how often a sync lists the team's users, channels
	// and members again: at least 5 minutes.
	DirectoryEvery time.Duration `koanf:"directory_every"`
	// RedocumentEvery is how often a closed day that keeps changing (its
	// threads' replies) offers its document again: at least an hour.
	RedocumentEvery time.Duration `koanf:"redocument_every"`
	// CloseAt is how long after midnight UTC yesterday's days close: at
	// least MinSlackFeedCloseAt, past Slack's last retry of an event.
	CloseAt time.Duration `koanf:"close_at"`
	// GapThreadLookback is how long before a gap a thread's latest reply
	// may be for the backfill to read its replies again too.
	GapThreadLookback time.Duration `koanf:"gap_thread_lookback"`
	// OrphanRetention is how long a feed whose install is gone keeps its
	// data before it is deleted.
	OrphanRetention time.Duration `koanf:"orphan_retention"`
}

// SlackFeedReadBudget bounds one fold of a feed's buffer, by its rows and
// their payloads' bytes: Bytes is at least SlackEventsBodyBytes, so the
// largest row always fits.
type SlackFeedReadBudget struct {
	Rows  int   `koanf:"rows"`
	Bytes int64 `koanf:"bytes"`
}

// SlackFollowConfig is the bot's answers to replies in a thread that don't
// mention it (foundry.slack.follow): taken only while the bot posted last
// there, apart from the person replying, within Window.
type SlackFollowConfig struct {
	Enabled bool `koanf:"enabled"`
	// Window is how long after the bot's last post in a thread a reply
	// reaches it unmentioned: at most foundry.slack.retention.threads.
	Window time.Duration `koanf:"window"`
}

// SlackBackfillConfig paces the foundry-slack-worker's reads of a feed's
// history (conversations.history and conversations.replies), which Slack
// allows an app outside its Marketplace once a minute per method and
// workspace, 15 messages a page. The slots are shared by every replica;
// for a relayed install, hosted's values bind and a local install's can
// only narrow them.
type SlackBackfillConfig struct {
	// HistoryPerMinute and RepliesPerMinute are each method's calls a
	// minute per Slack workspace: 1 to 50.
	HistoryPerMinute int `koanf:"history_per_minute"`
	RepliesPerMinute int `koanf:"replies_per_minute"`
	// PageLimit is the messages a call asks for: 1 to 999.
	PageLimit int `koanf:"page_limit"`
	// RepliesDays is how many of the newest days have their threads'
	// replies read: 1 to MaxSlackAppHistoryDays.
	RepliesDays int `koanf:"replies_days"`
	// GapCallsPerDay caps the calls a connector spends repairing gaps a day;
	// past it a gap's days are published as missing messages. 0 repairs none.
	GapCallsPerDay int `koanf:"gap_calls_per_day"`
	// MaxAttempts caps a read's attempts after errors; RetryBackoff is the
	// wait before the next, doubling.
	MaxAttempts  int           `koanf:"max_attempts"`
	RetryBackoff time.Duration `koanf:"retry_backoff"`
	// PollInterval is how often the worker looks for reads due.
	PollInterval time.Duration `koanf:"poll_interval"`
}

// SlackRelayConfig is hosted's relay (foundry.slack.relay): standalone
// installs linked to a Helix workspace, whose Slack requests hosted holds
// until they claim them, and whose calls to Slack it makes for them, as
// their installs (relayed installs). Off unless Enabled: the door answers
// its routes not found and the API refuses its methods.
type SlackRelayConfig struct {
	Enabled bool `koanf:"enabled"`
	// ClaimWait is the longest a claim waits for something to arrive: at
	// most MaxSlackRelayClaimWait, within the door's call. ClaimPoll is how
	// often it looks meanwhile, a plain indexed read: at most ClaimWait.
	ClaimWait time.Duration `koanf:"claim_wait"`
	ClaimPoll time.Duration `koanf:"claim_poll"`
	// DeliveryTTL is how long a bot's request (a mention, a message, a
	// click) waits for its install before it expires unanswered.
	DeliveryTTL time.Duration `koanf:"delivery_ttl"`
	// CallsPerMinute caps one link's calls to Slack on one API replica, an
	// abuse cap beside Slack's own limits; MaxCallBytes caps one call's
	// body: from MinSlackRelayCallBytes to MaxSlackRelayCallBytes.
	CallsPerMinute int   `koanf:"calls_per_minute"`
	MaxCallBytes   int64 `koanf:"max_call_bytes"`
	// What follows bounds the channel messages hosted holds for a relayed
	// install until it claims them.
	// FeedTTL is how long a row waits to be claimed before it is deleted
	// and recorded as a gap.
	FeedTTL time.Duration `koanf:"feed_ttl"`
	// FeedBatch and FeedBatchBytes bound one claim's rows: FeedBatchBytes
	// is at least SlackEventsBodyBytes, so the largest row always fits.
	FeedBatch      int   `koanf:"feed_batch"`
	FeedBatchBytes int64 `koanf:"feed_batch_bytes"`
	// FeedMaxRows is how many rows may wait per install; past it a row is
	// recorded as a gap instead.
	FeedMaxRows int `koanf:"feed_max_rows"`
}

// MaxSlackRelayClaimWait bounds foundry.slack.relay.claim_wait: a claim is
// one unary call, which the door and the load balancers in front hold open.
const MaxSlackRelayClaimWait = 20 * time.Second

// The bounds of foundry.slack.relay.max_call_bytes: a message the bot posts
// (50 blocks of 3,000 characters, with its JSON) fits the least; the most is
// what the door reads of a call.
const (
	MinSlackRelayCallBytes = 16 << 10
	MaxSlackRelayCallBytes = 1 << 20
)

// MaxSlackAppHistoryDays bounds the history the app reads for a feed:
// Slack's free plans keep 90 days, and data from them mustn't stay
// reachable longer.
const MaxSlackAppHistoryDays = 90

// MaxSlackFeedBackendInFlight bounds foundry.slack.feed.backend_in_flight:
// half the 25 connections each replica's database pool opens (a standalone
// install's, and hosted's db.max_open by default), so channel messages
// never hold the connections mentions and clicks need.
const MaxSlackFeedBackendInFlight = 25 / 2

// MinSlackFeedCloseAt bounds foundry.slack.feed.close_at from below: Slack
// retries an event at once, a minute later and five minutes later, so a day
// closed earlier may still be sent one of its messages.
const MinSlackFeedCloseAt = 6 * time.Minute

// SlackRetentionConfig is how long Foundry keeps what came from Slack, as
// little as it can (Slack's API terms): a message's text leaves its intake
// row once handled, whatever these say.
type SlackRetentionConfig struct {
	// Threads is how long after its last message an Assistant thread
	// started from Slack keeps its text: at most MaxSlackThreadRetention.
	Threads time.Duration `koanf:"threads"`
	// Intake is how long a handled message's row stays, so Slack's retries
	// of it are known: at least MinSlackIntakeRetention.
	Intake time.Duration `koanf:"intake"`
	// Replies is how long a reply's row stays after its turn ended.
	Replies time.Duration `koanf:"replies"`
}

// MaxSlackThreadRetention bounds foundry.slack.retention.threads: the
// Slack app's listing and Foundry's privacy policy promise that text from
// Slack is gone 30 days after a thread's last message.
const MaxSlackThreadRetention = 30 * 24 * time.Hour

// MinSlackLease bounds foundry.slack.lease from below. A message's claim is
// never renewed, and a card's Run waits for its action for up to
// model.FoundryAgentExecutingFor, around which come the session and Slack's
// calls (10 s each at most): a claim that ran out meanwhile would be handled
// again by another worker, and its reply lost or posted twice.
const MinSlackLease = model.FoundryAgentExecutingFor + time.Minute

// MinSlackIntakeRetention bounds foundry.slack.retention.intake from below:
// Slack retries an event for minutes after it is sent, and a retry whose
// row is gone would be taken as a new message.
const MinSlackIntakeRetention = time.Hour

// The foundry-events door's caps on Slack's request bodies, by route:
// Slack's own payloads, which the app doesn't choose. The Slack gate
// (EventsEndpointConfig.Slack) weighs a body of unknown length as the
// larger.
const (
	SlackEventsBodyBytes        = 512 << 10
	SlackInteractivityBodyBytes = 1 << 20
)

// InstallAllowed reports whether the Foundry workspace workspaceID may add
// the Slack app: any workspace while InstallAllowlist is empty, else those
// it lists.
func (s SlackConfig) InstallAllowed(workspaceID string) bool {
	return len(s.InstallAllowlist) == 0 || slices.Contains(s.InstallAllowlist, workspaceID)
}

// GmailConfig is Founder's live reading of each person's own Gmail
// (foundry.gmail), off for every workspace it doesn't list: a hosted
// deployment's only, through one Google OAuth client of its own.
type GmailConfig struct {
	// Workspaces are the workspace ids whose people may connect their Gmail;
	// empty, the default, is none, and nothing names them all.
	Workspaces []string `koanf:"workspaces"`
	// ClientID and ClientSecret are the Google OAuth client's.
	ClientID     string `koanf:"client_id"`
	ClientSecret string `koanf:"client_secret"`
	// SiteURL is the Foundry site's origin, whose /gmail/connected Google
	// returns a sign-in to.
	SiteURL string `koanf:"site_url"`
}

// Offered reports whether workspaceID's people may connect their Gmail and
// have Founder read it: only a workspace the list names (unlike
// SlackConfig.InstallAllowed, an empty list is nobody).
func (g GmailConfig) Offered(workspaceID string) bool {
	return slices.Contains(g.Workspaces, workspaceID)
}

// On reports whether any workspace is offered Gmail, so the API and the
// agent worker need what reading it takes.
func (g GmailConfig) On() bool { return len(g.Workspaces) > 0 }

// validate checks what the API and the agent worker read while a workspace
// is listed; agent is foundry.agent, whose turns read the mail.
func (g GmailConfig) validate(roles Roles, agent AssistantConfig) error {
	if !g.On() || !roles.API && !roles.AgentWorker {
		return nil
	}
	for i, id := range g.Workspaces {
		switch {
		case strings.TrimSpace(id) != id || id == "":
			return fmt.Errorf("foundry.gmail.workspaces[%d] %q must be a workspace id, with no spaces", i, id)
		case slices.Contains(g.Workspaces[:i], id):
			return fmt.Errorf("foundry.gmail.workspaces lists %q twice", id)
		}
	}
	for _, required := range []struct{ name, value string }{
		{"client_id", g.ClientID}, {"client_secret", g.ClientSecret}, {"site_url", g.SiteURL},
	} {
		if strings.TrimSpace(required.value) == "" {
			return fmt.Errorf("foundry.gmail.%s must be set when foundry.gmail.workspaces lists any", required.name)
		}
	}
	switch origin, err := validatedApplicationOrigin(g.SiteURL); {
	case err != nil:
		return fmt.Errorf("foundry.gmail.site_url: %w", err)
	case origin != g.SiteURL:
		return fmt.Errorf("foundry.gmail.site_url %q must be an origin, such as https://foundry.helix-db.com, with no path", g.SiteURL)
	case !agent.Enabled:
		return fmt.Errorf("foundry.gmail needs foundry.agent.enabled: only Founder reads a person's Gmail")
	}
	return nil
}

// validate checks what the roles read of an enabled app: the app's
// identity and secrets where the API or the worker runs hosted (a
// standalone install holds none: validateLocal), the feed's, the
// follow-ups', the backfill's and the relay's where they are on and the
// API or a worker reads them, and the worker's own settings where it runs.
// The feed and the follow-ups need the app on, whatever the roles. The door
// reads Enabled alone. agent is foundry.agent, whose turns a message waits
// on.
func (s SlackConfig) validate(roles Roles, local bool, agent AssistantConfig) error {
	if !s.Enabled {
		if s.ReadsHistory() {
			return fmt.Errorf("foundry.slack.feed.enabled and foundry.slack.follow.enabled need foundry.slack.enabled")
		}
		if s.UserSearch != SlackUserSearchOff {
			return fmt.Errorf("foundry.slack.user_search needs foundry.slack.enabled")
		}
		return nil
	}
	if !slices.Contains([]SlackUserSearch{SlackUserSearchOff, SlackUserSearchLegacy, SlackUserSearchRealtime}, s.UserSearch) {
		return fmt.Errorf("foundry.slack.user_search is %q, %q or empty (off): not %q", SlackUserSearchLegacy, SlackUserSearchRealtime, s.UserSearch)
	}
	if (roles.API || roles.SlackWorker) && !local {
		for _, required := range []struct{ name, value string }{
			{"client_id", s.ClientID}, {"app_id", s.AppID}, {"client_secret", s.ClientSecret}, {"signing_secret", s.SigningSecret},
		} {
			if strings.TrimSpace(required.value) == "" {
				return fmt.Errorf("foundry.slack.%s must be set when foundry.slack is enabled", required.name)
			}
		}
		switch origin, err := validatedApplicationOrigin(s.SiteURL); {
		case s.SiteURL == "":
			return fmt.Errorf("foundry.slack.site_url must be set when foundry.slack is enabled: the Foundry site's origin, such as https://foundry.helix-db.com")
		case err != nil:
			return fmt.Errorf("foundry.slack.site_url: %w", err)
		case origin != s.SiteURL:
			return fmt.Errorf("foundry.slack.site_url %q must be an origin, such as https://foundry.helix-db.com, with no path", s.SiteURL)
		}
		for i, id := range s.InstallAllowlist {
			switch {
			case strings.TrimSpace(id) != id || id == "":
				return fmt.Errorf("foundry.slack.install_allowlist[%d] %q must be a workspace id, with no spaces", i, id)
			case slices.Contains(s.InstallAllowlist[:i], id):
				return fmt.Errorf("foundry.slack.install_allowlist lists %q twice", id)
			}
		}
	}
	// The relay is hosted's: the API claims and calls for linked installs,
	// the Slack worker tells their conversations when they are offline.
	if (roles.API || roles.SlackWorker) && !local && s.Relay.Enabled {
		switch r := s.Relay; {
		case r.ClaimWait <= 0 || r.ClaimWait > MaxSlackRelayClaimWait:
			return fmt.Errorf("foundry.slack.relay.claim_wait is %s; it must be above 0 and at most %s", r.ClaimWait, MaxSlackRelayClaimWait)
		case r.ClaimPoll <= 0 || r.ClaimPoll > r.ClaimWait:
			return fmt.Errorf("foundry.slack.relay.claim_poll is %s; it must be above 0 and at most claim_wait (%s)", r.ClaimPoll, r.ClaimWait)
		case r.DeliveryTTL <= 0 || r.CallsPerMinute < 1:
			return fmt.Errorf("foundry.slack.relay delivery_ttl and calls_per_minute must be positive")
		case r.MaxCallBytes < MinSlackRelayCallBytes || r.MaxCallBytes > MaxSlackRelayCallBytes:
			return fmt.Errorf("foundry.slack.relay.max_call_bytes is %d; it must be from %d to %d", r.MaxCallBytes, MinSlackRelayCallBytes,
				MaxSlackRelayCallBytes)
		}
	}
	// Bot mode is hosted only: the API bounds its turns, the agent worker
	// its proposals, the Slack worker its people.
	if (roles.API || roles.AgentWorker || roles.SlackWorker) && !local {
		switch b := s.Bot; {
		case b.PerHour < 1 || b.PerUserPerHour < 1:
			return fmt.Errorf("foundry.slack.bot per_hour and per_user_per_hour must be positive")
		case b.ProposalTTL <= 0 || b.ProposalTTL > MaxSlackThreadRetention:
			return fmt.Errorf("foundry.slack.bot.proposal_ttl is %s; it must be above 0 and at most %s, while its thread may be kept",
				b.ProposalTTL, MaxSlackThreadRetention)
		}
	}
	// Channel messages reach the API, the sync worker folds them and the
	// Slack worker reads history and sweeps: each checks all of it, the
	// relay's too (a standalone install's are never read).
	if (roles.API || roles.SyncWorker || roles.SlackWorker) && s.ReadsHistory() {
		f, b, rl := s.Feed, s.Backfill, s.Relay
		switch {
		case f.BackendInFlight < 1 || f.BackendInFlight > MaxSlackFeedBackendInFlight:
			return fmt.Errorf("foundry.slack.feed.backend_in_flight is %d; it must be from 1 to %d, half a replica's database connections",
				f.BackendInFlight, MaxSlackFeedBackendInFlight)
		case s.Follow.Enabled && (s.Follow.Window <= 0 || s.Follow.Window > s.Retention.Threads):
			return fmt.Errorf("foundry.slack.follow.window is %s; it must be above 0 and at most foundry.slack.retention.threads (%s), while the thread is kept",
				s.Follow.Window, s.Retention.Threads)
		case rl.FeedTTL <= 0 || rl.FeedBatch < 1 || rl.FeedMaxRows < 1:
			return fmt.Errorf("foundry.slack.relay feed_ttl, feed_batch and feed_max_rows must be positive")
		case rl.FeedBatchBytes < SlackEventsBodyBytes:
			return fmt.Errorf("foundry.slack.relay.feed_batch_bytes is %d; it must be at least %d, or the largest row is never delivered",
				rl.FeedBatchBytes, SlackEventsBodyBytes)
		case !f.Enabled:
			// The rest is the feed's alone.
		case f.Spacing <= 0 || f.ReadBudget.Rows < 1 || f.MaxBufferedRows < 1 || f.GapThreadLookback < 0 || f.OrphanRetention <= 0:
			return fmt.Errorf("foundry.slack.feed spacing, read_budget.rows, max_buffered_rows and orphan_retention must be positive, and gap_thread_lookback not negative")
		case f.ReadBudget.Bytes < SlackEventsBodyBytes:
			return fmt.Errorf("foundry.slack.feed.read_budget.bytes is %d; it must be at least %d, or the largest row is never folded",
				f.ReadBudget.Bytes, SlackEventsBodyBytes)
		case f.DirectoryEvery < 5*time.Minute:
			return fmt.Errorf("foundry.slack.feed.directory_every is %s; it must be at least 5m0s", f.DirectoryEvery)
		case f.RedocumentEvery < time.Hour:
			return fmt.Errorf("foundry.slack.feed.redocument_every is %s; it must be at least 1h0m0s", f.RedocumentEvery)
		case f.CloseAt < MinSlackFeedCloseAt || f.CloseAt >= 24*time.Hour:
			return fmt.Errorf("foundry.slack.feed.close_at is %s; it must be from %s, past Slack's last retry, to under 24h after midnight UTC",
				f.CloseAt, MinSlackFeedCloseAt)
		case b.HistoryPerMinute < 1 || b.HistoryPerMinute > 50 || b.RepliesPerMinute < 1 || b.RepliesPerMinute > 50:
			return fmt.Errorf("foundry.slack.backfill history_per_minute and replies_per_minute must be from 1 to 50")
		case b.PageLimit < 1 || b.PageLimit > 999:
			return fmt.Errorf("foundry.slack.backfill.page_limit is %d; it must be from 1 to 999", b.PageLimit)
		case b.RepliesDays < 1 || b.RepliesDays > MaxSlackAppHistoryDays:
			return fmt.Errorf("foundry.slack.backfill.replies_days is %d; it must be from 1 to %d", b.RepliesDays, MaxSlackAppHistoryDays)
		case b.GapCallsPerDay < 0 || b.MaxAttempts < 1 || b.RetryBackoff <= 0 || b.PollInterval <= 0:
			return fmt.Errorf("foundry.slack.backfill max_attempts, retry_backoff and poll_interval must be positive, and gap_calls_per_day not negative")
		}
	}
	if !roles.SlackWorker {
		return nil
	}
	r := s.Retention
	switch {
	case s.HTTP.Listen == "":
		return fmt.Errorf("foundry.slack.http.listen must be set when 'foundry-slack-worker' is in tasks")
	case s.PollInterval <= 0 || s.Concurrency < 1 || s.MaxAttempts < 1 || s.RetryBackoff <= 0:
		return fmt.Errorf("foundry.slack poll_interval, concurrency, max_attempts and retry_backoff must be positive")
	case s.Lease < MinSlackLease:
		return fmt.Errorf("foundry.slack.lease is %s; it must be at least %s, past a card's run and the Slack calls around it", s.Lease, MinSlackLease)
	case !(s.APIShare > 0 && s.APIShare <= 1):
		// Written so NaN is refused too.
		return fmt.Errorf("foundry.slack.api_share is %v; it must be above 0 and at most 1", s.APIShare)
	case s.BusyWait < agent.AttemptTimeout():
		return fmt.Errorf("foundry.slack.busy_wait %s must be at least a turn's attempt, foundry.agent.max_wall_secs plus a minute (%s)",
			s.BusyWait, agent.AttemptTimeout())
	case r.Threads <= 0 || r.Threads > MaxSlackThreadRetention:
		return fmt.Errorf("foundry.slack.retention.threads is %s; it must be above 0 and at most %s", r.Threads, MaxSlackThreadRetention)
	case r.Intake < MinSlackIntakeRetention:
		return fmt.Errorf("foundry.slack.retention.intake is %s; it must be at least %s, past Slack's retries", r.Intake, MinSlackIntakeRetention)
	case r.Replies <= 0:
		return fmt.Errorf("foundry.slack.retention.replies must be positive")
	}
	return nil
}

// GraphAgentConfig is the ontology agent sidecar of the graph worker.
type GraphAgentConfig struct {
	Addr string `koanf:"addr"`
	// WorkDir is the volume the worker shares with the sidecar, which serves
	// it read-only as --files-root.
	WorkDir string `koanf:"work_dir"`
	// MaxWorkBytes caps the snapshots one load unpacks into WorkDir; the
	// volume holds Concurrency times it.
	MaxWorkBytes int64 `koanf:"max_work_bytes"`
	// CacheKeepBytes is what the worker's snapshot cache keeps of files no
	// load uses, for the next loads (ontologyagent.SnapshotCache.KeepBytes):
	// every sync replaces its snapshots, so the old ones go past it.
	CacheKeepBytes int64 `koanf:"cache_keep_bytes"`
}

// MonthBudget is the graph budget of the UTC calendar month now is in: what
// the workspace's jobs created since its first day may spend, MonthlyUSD,
// of which work no person started leaves MaxJobUSD
// (model.FoundryGraphBudget.CapFor).
func (g GraphConfig) MonthBudget(now time.Time) model.FoundryGraphBudget {
	now = now.UTC()
	return model.FoundryGraphBudget{
		Since:         time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC),
		CapMicros:     int64(math.Round(g.MonthlyUSD * 1e6)),
		ReserveMicros: int64(math.Round(g.MaxJobUSD * 1e6)),
	}
}

// GraphRetryFloor is the least foundry.graph.retry_backoff and lease may be:
// twice the agent's Helix timeout, so a write that timed out has committed or
// not by the time the retry reads the store, and an attempt stops writing a
// Helix timeout before its lease could lapse.
func (g GraphConfig) GraphRetryFloor() time.Duration {
	return 2 * time.Duration(g.HelixTimeoutSecs) * time.Second
}

// MaxDocumentBytes bounds each of foundry.documents' caps: the backend returns a
// document whole in one gRPC message to the WFE (GetFoundryDocumentBytes),
// whose client takes at most 4 MiB.
const MaxDocumentBytes = 3 << 20

// MaxDocumentsPerStream bounds foundry.documents.max_per_stream: a load sends
// every document it waits for in one Extract request, about 400 bytes each,
// and a version reads up to 20 sets, so 20 streams at this cap fit the
// agent's 32 MiB message with room to spare. More needs paged extracts.
const MaxDocumentsPerStream = 1000

func (d DocumentsConfig) validate() error {
	if d.MaxPerWorkspace < 1 || d.UploadTTL <= 0 || d.UploadTTL > 7*24*time.Hour {
		return fmt.Errorf("foundry.documents max_per_workspace and upload_ttl (at most 7 days) must be positive")
	}
	if d.MaxPerStream < 1 || d.MaxPerStream > MaxDocumentsPerStream {
		return fmt.Errorf("foundry.documents.max_per_stream is %d; it must be 1 to %d, as one load sends a version's documents in one request",
			d.MaxPerStream, MaxDocumentsPerStream)
	}
	for _, c := range []struct {
		key string
		max int64
	}{{"max_bytes", d.MaxBytes}, {"max_table_bytes", d.MaxTableBytes}, {"max_pdf_bytes", d.MaxPDFBytes}} {
		if c.max <= 0 || c.max > MaxDocumentBytes {
			return fmt.Errorf("foundry.documents.%s is %d; it must be positive, and a document is returned whole in one gRPC message, so at most %d",
				c.key, c.max, MaxDocumentBytes)
		}
	}
	for _, mediaType := range d.MediaTypes {
		if mediaType.Format() == "" {
			return fmt.Errorf("foundry.documents.media_types has %q, which Foundry does not store", mediaType)
		}
	}
	return nil
}

// AgentAttemptMargin is what an agent generation's attempt needs beyond the
// agent's wall-time cap: the snapshot downloads before the call, and the two
// minutes the call may outlast the cap (ontologyagent.TurnTail).
const AgentAttemptMargin = 5 * time.Minute

// OntologyConfig drives the foundry-ontology-worker, which drafts
// ontologies with the ontology agent from the snapshots in
// foundry.sync.data_bucket.
type OntologyConfig struct {
	HTTP         ServiceHTTPConfig `koanf:"http"`
	PollInterval time.Duration     `koanf:"poll_interval"`
	// Lease is how long a claimed generation stays owned without a renewal.
	Lease time.Duration `koanf:"lease"`
	// Timeout bounds one attempt: the downloads and the agent's turn.
	Timeout time.Duration `koanf:"timeout"`
	// MaxAttempts caps a generation's attempts at a failure a retry may fix;
	// the agent's internal error (INTERNAL) gets at most
	// ontologyagent.InternalAttempts.
	MaxAttempts int `koanf:"max_attempts"`
	// MaxTables caps the tables, synced and table files, one generation reads.
	MaxTables int `koanf:"max_tables"`
	// PerHour caps the generations a workspace may start in an hour; the
	// backend checks it when one is requested.
	PerHour int `koanf:"per_hour"`
	// AnswerDays is how long a generation waits for answers to the agent's
	// questions: after it, the worker answers each with the agent's default
	// and carries on, so an ontology is never held by questions no one
	// answers. The API says when (answers_due_at).
	AnswerDays int `koanf:"answer_days"`
	// MaxQuestionRounds caps the rounds of questions one generation may
	// ask: each answer pays for another turn, which counts toward no hourly
	// cap, so a turn that asks once the generation has had this many fails
	// it.
	MaxQuestionRounds int `koanf:"max_question_rounds"`
	// Concurrency is the drafts one worker runs at once, each holding one
	// of the agent's turns (its --max-concurrent-turns, which must be at
	// least this plus the graph worker's jobs at once plus two, for a
	// revision and an enrichment measure). The drafts share one snapshot
	// cache, which keeps every file an attempt reads until it ends.
	Concurrency int `koanf:"concurrency"`
	// RevisionLane runs revisions (an edit's preview or save) in a lane of
	// their own, one at a time beside the drafts, so an edit never waits
	// behind a draft; the agent then needs a turn for it. Off, drafts and
	// revisions share the Concurrency slots, the one due longest first, as a
	// hosted replica sized for one attempt at a time runs them.
	RevisionLane bool        `koanf:"revision_lane"`
	Agent        AgentConfig `koanf:"agent"`
	// SplitSubgraphs lets :revise take a partition, which splits a version
	// into subgraphs (HELIX_FOUNDRY__ONTOLOGY__SPLIT_SUBGRAPHS), a question
	// pick the subgraphs it reads (its scope's pick; auto and all are taken
	// either way), and subgraph drafting run: plans, their proposals, a
	// version's split proposal, plan advice and verifying a subgraph
	// (api/ontology_plans.go); off by default. It gates nothing else: a
	// split or plan step already queued still runs, split versions still
	// read and load, and making a version current still moves the load
	// between versions that differ in subgraphs alone.
	SplitSubgraphs bool `koanf:"split_subgraphs"`
	// PlanAdvice bounds plan advice (AdviseOntologyPlan), which only runs
	// while SplitSubgraphs is on: plan_advice.per_user_per_hour is one
	// person's calls an hour (30; HELIX_FOUNDRY__ONTOLOGY__PLAN_ADVICE__PER_USER_PER_HOUR)
	// and plan_advice.monthly_usd a workspace's month of them (1.0;
	// HELIX_FOUNDRY__ONTOLOGY__PLAN_ADVICE__MONTHLY_USD). They count the
	// rows of kind plan_advice in company research's ledger, apart from its
	// research and goals, which never count advice. A call past either
	// answers one draft with no reason, as any failure of advice does.
	PlanAdvice CompanyResearchConfig `koanf:"plan_advice"`
}

// AnswerWait is AnswerDays as a duration.
func (o OntologyConfig) AnswerWait() time.Duration {
	return time.Duration(o.AnswerDays) * 24 * time.Hour
}

// AgentConfig is the ontology agent the worker drafts with: a
// sidecar in the worker's pod serving gRPC on loopback, reading the snapshots
// the worker decompresses into WorkDir.
type AgentConfig struct {
	// Addr is the sidecar's gRPC address.
	Addr string `koanf:"addr"`
	// WorkDir is the volume the worker shares with the sidecar, which serves
	// it as --files-root.
	WorkDir string      `koanf:"work_dir"`
	Limits  AgentLimits `koanf:"limits"`
	// MaxWorkBytes caps the snapshots one generation unpacks into WorkDir;
	// it stays below the volume's size.
	MaxWorkBytes int64 `koanf:"max_work_bytes"`
	// CacheKeepBytes is what the worker's snapshot cache keeps of files no
	// generation uses (ontologyagent.SnapshotCache.KeepBytes).
	CacheKeepBytes int64 `koanf:"cache_keep_bytes"`
}

// AgentLimits are the caps the agent enforces on one turn.
// foundry.ontology.timeout must leave AgentAttemptMargin above max_wall_secs.
type AgentLimits struct {
	MaxUSD      float64 `koanf:"max_usd"`
	MaxSteps    int     `koanf:"max_steps"`
	MaxWallSecs int     `koanf:"max_wall_secs"`
}

// AIConfig is where Foundry's model calls go (package ai):
// the deployment's default, the provider kinds an owner may choose for a
// workspace instead, and how a choice is tested before it is used.
type AIConfig struct {
	// Default is the deployment's provider. Hosted it is Helix's Claude and
	// required; locally it is the install's own, and none while Provider is
	// empty, so model work is refused until an owner chooses one.
	Default AIDefault `koanf:"default"`
	// Extra are providers beside Default, keyed by kind (anthropic or
	// openai, never Default's own), each with the deployment's key for it:
	// a Founder turn of a workspace on Default may run on any of their
	// catalog models too, on that provider and key, priced by the catalog.
	// Every other model call, and a workspace on its own provider, keeps
	// to its one provider. Hosted, Helix's OpenAI key beside its Claude is
	// foundry.ai.extra.openai.api_key, HELIX_FOUNDRY__AI__EXTRA__OPENAI__API_KEY
	// in the environment. None is none.
	Extra map[string]AIExtra `koanf:"extra"`
	// Kinds are the provider kinds owners may choose: the rollout gate. A kind
	// is added once the ontology-agent image implements it.
	Kinds []string `koanf:"kinds"`
	// AllowPrivateHosts lets endpoints be http and private addresses; local
	// mode only.
	AllowPrivateHosts bool `koanf:"allow_private_hosts"`
	// CallTimeout bounds one JSON or text call attempt.
	CallTimeout time.Duration `koanf:"call_timeout"`
	Probe       AIProbe       `koanf:"probe"`
}

// AIDefault is the deployment's provider, read as an owner's saved
// choice is: Provider is its kind ("" none), BaseURL, Endpoint, Region and
// API the kind's endpoint, and APIKey the key its calls send.
// ContextTokens is the context window an Ollama server loads the models
// with; 0 is the ai package's default.
type AIDefault struct {
	Provider      string   `koanf:"provider"`
	APIKey        string   `koanf:"api_key"`
	BaseURL       string   `koanf:"base_url"`
	Endpoint      string   `koanf:"endpoint"`
	Region        string   `koanf:"region"`
	API           string   `koanf:"api"`
	ContextTokens uint32   `koanf:"context_tokens"`
	Models        AIModels `koanf:"models"`
}

// AIExtra is a provider beside the default (AIConfig.Extra): its kind is
// its key in the map, and APIKey the key its calls send.
type AIExtra struct {
	APIKey string `koanf:"api_key"`
}

// AIModels names a model per task: drafting ontologies, answering
// questions, reading documents and checking the facts read.
type AIModels struct {
	Draft   string `koanf:"draft"`
	Ask     string `koanf:"ask"`
	Extract string `koanf:"extract"`
	Verify  string `koanf:"verify"`
}

// AIProbeOverhead is the most a probe's claim is held past
// foundry.ai.probe.timeout: the foundry-ask-worker waits for its sidecar to
// answer, lets the Probe call end its checks, and records the outcome
// (AskReadyWait, and its probeTail and finishTimeout). The lease covers it
// all, so no other replica probes the same key while one still is.
const AIProbeOverhead = time.Minute

// AIToolCheckTimeout bounds the Assistant's tool check of a setting the
// sidecar passed (llm.CheckTools, its few calls together), which the
// foundry-ask-worker runs while foundry.agent is on: the lease covers it
// too, past AIProbeOverhead, so a slow probe never leaves it no time.
const AIToolCheckTimeout = 2 * time.Minute

// AIProbe is how the foundry-ask-worker tests a saved choice: it
// polls every PollInterval, a probe runs at most Timeout under a Lease of at
// least Timeout plus AIProbeOverhead, a probe that loses its worker
// is tried MaxAttempts times, and a workspace saves at most PerHour choices
// an hour.
type AIProbe struct {
	PollInterval time.Duration `koanf:"poll_interval"`
	Timeout      time.Duration `koanf:"timeout"`
	Lease        time.Duration `koanf:"lease"`
	PerHour      int           `koanf:"per_hour"`
	MaxAttempts  int           `koanf:"max_attempts"`
}

// validate checks foundry.ai for a process that serves or makes model calls.
// Hosted Foundry runs on Helix's Claude: an anthropic default naming every model,
// public https endpoints only and no Ollama (a hosted Ollama would be a
// public server with no key); the key, and each extra's, is required where
// model calls are made. Extras sit beside a default only. Locally an empty
// provider is none. The kinds, endpoints and models
// themselves are the ai package's to check when the process starts.
func (a AIConfig) validate(local, modelCalls bool) error {
	p := a.Probe
	d := a.Default
	models := d.Models
	switch {
	case len(a.Kinds) == 0:
		return fmt.Errorf("foundry.ai.kinds must name at least one provider kind")
	case a.CallTimeout <= 0:
		return fmt.Errorf("foundry.ai.call_timeout must be positive")
	case p.PollInterval <= 0 || p.Timeout <= 0 || p.PerHour < 1 || p.MaxAttempts < 1:
		return fmt.Errorf("foundry.ai.probe poll_interval, timeout, per_hour and max_attempts must be positive")
	case p.Lease < p.Timeout+AIProbeOverhead:
		return fmt.Errorf("foundry.ai.probe.lease %s must be at least its timeout %s plus %s for the sidecar to answer and the outcome to be recorded",
			p.Lease, p.Timeout, AIProbeOverhead)
	case d.Provider == "" && d != (AIDefault{}):
		return fmt.Errorf("foundry.ai.default has settings but no provider")
	case d.Provider != "" && (models.Draft == "" || models.Ask == "" || models.Extract == "" || models.Verify == ""):
		return fmt.Errorf("foundry.ai.default.models must name draft, ask, extract and verify")
	case d.Provider == "" && len(a.Extra) > 0:
		return fmt.Errorf("foundry.ai.extra sits beside foundry.ai.default, which names no provider (an install that finds its default finds its extras too)")
	}
	if local {
		return nil
	}
	switch {
	case a.AllowPrivateHosts:
		return fmt.Errorf("foundry.ai.allow_private_hosts is for local mode only")
	case slices.Contains(a.Kinds, "ollama"):
		return fmt.Errorf("foundry.ai.kinds cannot offer ollama in cloud")
	case d.Provider != "anthropic":
		return fmt.Errorf("foundry.ai.default.provider is %q; in cloud it must be anthropic, Helix's Claude", d.Provider)
	case modelCalls && d.APIKey == "":
		return fmt.Errorf("foundry.ai.default.api_key must be set where Foundry's workers or foundry-read run")
	}
	for _, kind := range slices.Sorted(maps.Keys(a.Extra)) {
		if modelCalls && a.Extra[kind].APIKey == "" {
			return fmt.Errorf("foundry.ai.extra.%s.api_key must be set where Foundry's workers or foundry-read run", kind)
		}
	}
	return nil
}

// loopback reports whether addr, a host and port, dials this machine. Each
// process that calls the ontology agent sends it model keys in plaintext
// gRPC metadata, so the agent must be the process's own sidecar (its pod's,
// or locally the compose stack's shared network namespace).
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// SyncConfig drives the foundry-sync-worker, which copies connector
// tables into S3 snapshots.
type SyncConfig struct {
	HTTP ServiceHTTPConfig `koanf:"http"`
	// DataBucket holds the snapshots.
	DataBucket   string        `koanf:"data_bucket"`
	PollInterval time.Duration `koanf:"poll_interval"`
	// Lease is how long a claimed sync stays owned without a renewal.
	Lease time.Duration `koanf:"lease"`
	// Timeout bounds one attempt.
	Timeout time.Duration `koanf:"timeout"`
	// Concurrency is how many syncs one worker runs at once; its scratch
	// volume holds that many syncs' downloads and snapshot files.
	Concurrency int `koanf:"concurrency"`
	// MaxRunningPerWorkspace is how many syncs of one workspace run at once
	// across the workers, in each of two classes (event sources' syncs, and
	// the rest), so a workspace with many connectors can't hold every worker.
	MaxRunningPerWorkspace int   `koanf:"max_running_per_workspace"`
	MaxAttempts            int   `koanf:"max_attempts"`
	MaxRowsPerTable        int64 `koanf:"max_rows_per_table"`
	// MaxTableBytes caps one table's snapshot, uncompressed, for every kind.
	// At most MaxSnapshotBytes, so its gzip stays under S3's 5 GiB single PUT.
	MaxTableBytes int64 `koanf:"max_table_bytes"`
	// MaxSourceBytes caps the stored bytes of one file source table, which a
	// sync downloads to the worker's scratch volume.
	MaxSourceBytes int64 `koanf:"max_source_bytes"`
	// MaxConnectorBytes caps the stored bytes of the tables one file source
	// sync reads, which bounds its time; at least MaxSourceBytes.
	MaxConnectorBytes int64 `koanf:"max_connector_bytes"`
	// SchedulePoll is how often due connectors are queued, at most ScheduleBatch a tick.
	SchedulePoll  time.Duration `koanf:"schedule_poll"`
	ScheduleBatch int           `koanf:"schedule_batch"`
	// ReplacedSnapshotGrace is how long a replaced snapshot outlives its
	// replacement before the sweep may delete it: it covers a load that
	// resolved the table but has not pinned it yet.
	ReplacedSnapshotGrace time.Duration `koanf:"replaced_snapshot_grace"`
	// ChangeRetention is how long change batches are kept.
	ChangeRetention time.Duration `koanf:"change_retention"`
	// RefreshPoll is how often owed graph refreshes are queued.
	RefreshPoll time.Duration `koanf:"refresh_poll"`
}

// MaxSnapshotBytes is the most foundry.sync.max_table_bytes may be.
const MaxSnapshotBytes = 4 << 30

// validateLimits checks the byte limits connector tests and syncs share.
func (s SyncConfig) validateLimits() error {
	switch {
	case s.MaxTableBytes <= 0 || s.MaxTableBytes > MaxSnapshotBytes:
		return fmt.Errorf("foundry.sync.max_table_bytes must be positive and at most %d", int64(MaxSnapshotBytes))
	case s.MaxSourceBytes <= 0 || s.MaxConnectorBytes < s.MaxSourceBytes:
		return fmt.Errorf("foundry.sync.max_source_bytes must be positive and max_connector_bytes at least max_source_bytes")
	}
	return nil
}

// EventsEndpointConfig is the foundry-events role: the HTTP door that
// takes API sources' pieces, POST /v1/sources/{id}/pieces with a send token
// as the bearer, and forwards them to the backend's SendFoundryEvents. It
// first runs the backend's stateless rules under foundry.events' piece
// limits, so a send they refuse never reaches the backend. It holds no
// secret and stores nothing.
//
// A request passes, cheapest first: the address's bucket, the wire caps
// (MaxBodyBytes), the pod's bucket and its in-flight bounds, then the send
// token, looked up again past ValidatedFor. Its bounds are checked only
// where the role runs (Validate); PublicURL wherever the config loads, since
// the MCP reads it.
//
// Slack's routes (foundry.slack) pass a gate of their own, Slack, so a flood
// of either never refuses the other.
type EventsEndpointConfig struct {
	// GRPC and HTTP are the role's listeners; HTTP takes the pieces.
	GRPC ServiceGRPCConfig `koanf:"grpc"`
	HTTP ServiceHTTPConfig `koanf:"http"`
	// Backend is the backend the door forwards each send to.
	Backend BackendClientConfig `koanf:"backend"`
	// PublicURL is the door's origin, such as https://ingest.helix-db.com,
	// which the MCP gives senders. Empty means the deployment has no HTTP door.
	PublicURL string `koanf:"public_url"`
	// MaxBodyBytes caps a request's body on the wire. Its data may be
	// pretty-printed, so it is above max_send_bytes, which the door checks on
	// the data compacted.
	MaxBodyBytes int64 `koanf:"max_body_bytes"`
	// AddressRequestsPerSecond and AddressBurstRequests bound each client's
	// requests on a pod: for the sends, an address and the API source it
	// sends to, so the senders sharing an address (Clay's customers) never
	// spend each other's; an address has ten times them across its sources.
	// They sit above one workspace's send rate, so they never bind a single
	// source.
	AddressRequestsPerSecond int `koanf:"address_requests_per_second"`
	AddressBurstRequests     int `koanf:"address_burst_requests"`
	// AddressMaxInFlight is how many requests one client (for the sends, an
	// address and its source) may have in flight on a pod, its bodies' bytes
	// included, held until each is answered; an address has twice it across
	// its sources, within the bounds below. It stays below MaxInFlight, and
	// its bodies at most MaxBodyBytes each below MaxBytesInFlight, so one
	// address, slow bodies and all, never holds all of a pod's room.
	AddressMaxInFlight int `koanf:"address_max_in_flight"`
	// RequestsPerSecond and BurstRequests bound a pod's requests.
	RequestsPerSecond int `koanf:"requests_per_second"`
	BurstRequests     int `koanf:"burst_requests"`
	// MaxInFlight is how many requests a pod serves at once, and
	// MaxBytesInFlight how many bytes of their bodies it holds, a body of
	// unknown length weighing MaxBodyBytes. A request past either is refused,
	// never queued.
	MaxInFlight      int   `koanf:"max_in_flight"`
	MaxBytesInFlight int64 `koanf:"max_bytes_in_flight"`
	// ValidatedFor is how long a pod admits a send token it found live
	// without looking it up again. The backend reads the token again on every
	// send, so a revoked token's sends are refused at once all the same.
	ValidatedFor time.Duration `koanf:"validated_for"`
	// Slack is the gate of Slack's routes, its bodies capped at
	// SlackEventsBodyBytes and SlackInteractivityBodyBytes. Slack sends from
	// few addresses, so its address bounds are wide.
	Slack DoorGateConfig `koanf:"slack"`
	// SlackFeed and SlackReply are the gates of Slack's channel messages
	// (slack.ClassFeed) and of replies in threads (slack.ClassReply), each
	// held until the backend answers, so a flood of a channel's messages
	// never refuses a mention, a click or a reply to the bot. Only events
	// are sorted into them, so their bodies are capped at
	// SlackEventsBodyBytes.
	SlackFeed  DoorGateConfig `koanf:"slack_feed"`
	SlackReply DoorGateConfig `koanf:"slack_reply"`
	// Relay is the gate of the Slack relay's calls from linked installs
	// (foundry.slack.relay), apart from Slack's and the sends', its bodies
	// capped at MaxSlackRelayCallBytes. A claim, which waits up to
	// claim_wait, holds one of RelayMaxWaiting places instead, and a link
	// has one claim waiting per pod.
	Relay           DoorGateConfig `koanf:"relay"`
	RelayMaxWaiting int            `koanf:"relay_max_waiting"`
}

// DoorGateConfig is one gate of the foundry-events door: what a pod admits
// of one class of its routes, apart from the others'. A request is charged
// to its address's bucket, then takes one of its address's places in
// flight, then the pod's place, its body's bytes and the pod's bucket; past
// any bound it is refused, never queued.
type DoorGateConfig struct {
	// AddressRequestsPerSecond and AddressBurstRequests bound each client
	// address's requests on a pod.
	AddressRequestsPerSecond int `koanf:"address_requests_per_second"`
	AddressBurstRequests     int `koanf:"address_burst_requests"`
	// AddressMaxInFlight is how many requests one client address may have
	// in flight on a pod, held until each is answered: below MaxInFlight,
	// and that many of the largest bodies below MaxBytesInFlight, so one
	// address never holds all of a pod's room.
	AddressMaxInFlight int `koanf:"address_max_in_flight"`
	// RequestsPerSecond and BurstRequests bound a pod's requests.
	RequestsPerSecond int `koanf:"requests_per_second"`
	BurstRequests     int `koanf:"burst_requests"`
	// MaxInFlight is how many requests a pod serves at once, and
	// MaxBytesInFlight how many bytes of their bodies it holds, a body of
	// unknown length weighing the largest a body may be.
	MaxInFlight      int   `koanf:"max_in_flight"`
	MaxBytesInFlight int64 `koanf:"max_bytes_in_flight"`
}

// SendGate is the gate of the door's sends and reminders: the endpoint's
// own bounds, its bodies capped at MaxBodyBytes.
func (d EventsEndpointConfig) SendGate() DoorGateConfig {
	return DoorGateConfig{
		AddressRequestsPerSecond: d.AddressRequestsPerSecond, AddressBurstRequests: d.AddressBurstRequests, AddressMaxInFlight: d.AddressMaxInFlight,
		RequestsPerSecond: d.RequestsPerSecond, BurstRequests: d.BurstRequests, MaxInFlight: d.MaxInFlight, MaxBytesInFlight: d.MaxBytesInFlight,
	}
}

// validate checks g, named by prefix, for bodies of at most maxBody bytes.
func (g DoorGateConfig) validate(prefix string, maxBody int64) error {
	for _, v := range []struct {
		name  string
		value int64
	}{
		{"address_requests_per_second", int64(g.AddressRequestsPerSecond)}, {"address_burst_requests", int64(g.AddressBurstRequests)},
		{"address_max_in_flight", int64(g.AddressMaxInFlight)},
		{"requests_per_second", int64(g.RequestsPerSecond)}, {"burst_requests", int64(g.BurstRequests)},
		{"max_in_flight", int64(g.MaxInFlight)}, {"max_bytes_in_flight", g.MaxBytesInFlight},
	} {
		if v.value <= 0 {
			return fmt.Errorf("%s.%s must be positive", prefix, v.name)
		}
	}
	switch {
	case g.MaxBytesInFlight < maxBody:
		return fmt.Errorf("%s.max_bytes_in_flight must be at least max_body_bytes, or the largest body is always refused", prefix)
	case g.AddressMaxInFlight >= g.MaxInFlight || int64(g.AddressMaxInFlight)*maxBody >= g.MaxBytesInFlight:
		return fmt.Errorf("%s.address_max_in_flight is %d; it must be below max_in_flight (%d), and that many bodies of max_body_bytes below max_bytes_in_flight (%d), so one address never holds all of a pod's room",
			prefix, g.AddressMaxInFlight, g.MaxInFlight, g.MaxBytesInFlight)
	}
	return nil
}

// EventEnvelopeBytes is the least room foundry.events.endpoint.max_body_bytes
// leaves a body beyond foundry.events.max_send_bytes: for its pieces' ids and
// times, its client_token and its JSON's punctuation.
const EventEnvelopeBytes = 128 << 10

// MaxEventValidatedFor bounds foundry.events.endpoint.validated_for: a token
// revoked meanwhile still reaches the backend, which refuses it, for as long.
const MaxEventValidatedFor = 5 * time.Minute

// Validate checks the door's bounds where the foundry-events role runs.
// sendBytes is foundry.events.max_send_bytes, a send's compacted data, which
// a body must hold with its envelope; a body stays within MaxEventSendBytes,
// as the request the door forwards it in does. Its Slack gates are checked
// whether or not foundry.slack is on.
func (d EventsEndpointConfig) Validate(sendBytes int) error {
	switch least := int64(sendBytes) + EventEnvelopeBytes; {
	case d.GRPC.Listen == "" || d.HTTP.Listen == "":
		return fmt.Errorf("foundry.events.endpoint grpc.listen and http.listen must be set when 'foundry-events' is in services")
	case d.Backend.Address == "":
		return fmt.Errorf("foundry.events.endpoint.backend.address must be set when 'foundry-events' is in services")
	case d.MaxBodyBytes < least || d.MaxBodyBytes > MaxEventSendBytes:
		return fmt.Errorf("foundry.events.endpoint.max_body_bytes is %d; it must be from foundry.events.max_send_bytes plus %d (%d) to %d",
			d.MaxBodyBytes, EventEnvelopeBytes, least, MaxEventSendBytes)
	case d.ValidatedFor <= 0 || d.ValidatedFor > MaxEventValidatedFor:
		return fmt.Errorf("foundry.events.endpoint.validated_for is %s; it must be above 0 and at most %s", d.ValidatedFor, MaxEventValidatedFor)
	}
	if err := d.SendGate().validate("foundry.events.endpoint", d.MaxBodyBytes); err != nil {
		return err
	}
	if err := d.Slack.validate("foundry.events.endpoint.slack", max(SlackEventsBodyBytes, SlackInteractivityBodyBytes)); err != nil {
		return err
	}
	if err := d.SlackFeed.validate("foundry.events.endpoint.slack_feed", SlackEventsBodyBytes); err != nil {
		return err
	}
	if err := d.SlackReply.validate("foundry.events.endpoint.slack_reply", SlackEventsBodyBytes); err != nil {
		return err
	}
	if d.RelayMaxWaiting < 1 {
		return fmt.Errorf("foundry.events.endpoint.relay_max_waiting must be positive")
	}
	return d.Relay.validate("foundry.events.endpoint.relay", MaxSlackRelayCallBytes)
}

// EventsConfig drives event sources (connector kind events), which
// people and their agents send pieces of JSON to. Every plan has the same.
type EventsConfig struct {
	// Endpoint is the foundry-events role, the HTTP door to event sources
	// beside the MCP's send tool.
	Endpoint EventsEndpointConfig `koanf:"endpoint"`
	// MaxSourcesPerWorkspace is how many live event sources a workspace may
	// have, and MaxTokensPerSource how many live send tokens a source may.
	MaxSourcesPerWorkspace int `koanf:"max_sources_per_workspace"`
	MaxTokensPerSource     int `koanf:"max_tokens_per_source"`
	// MaxPiecesPerSend, MaxSendBytes and MaxPieceBytes bound one send: its
	// pieces, the compacted data of them all, and that of one.
	MaxPiecesPerSend int `koanf:"max_pieces_per_send"`
	MaxSendBytes     int `koanf:"max_send_bytes"`
	MaxPieceBytes    int `koanf:"max_piece_bytes"`
	// MaxFields is how many top-level fields a source's pieces may carry.
	MaxFields int `koanf:"max_fields"`
	// The send rates, a sustained rate and a burst, per source and per
	// workspace.
	SourceSendsPerSecond    int `koanf:"source_sends_per_second"`
	SourceSendsBurst        int `koanf:"source_sends_burst"`
	WorkspaceSendsPerSecond int `koanf:"workspace_sends_per_second"`
	WorkspaceSendsBurst     int `koanf:"workspace_sends_burst"`
	// WorkspacePiecesPerDay and WorkspaceBytesPerDay cap what a workspace
	// sends in a UTC day: its pieces, and their compacted data.
	WorkspacePiecesPerDay int64 `koanf:"workspace_pieces_per_day"`
	WorkspaceBytesPerDay  int64 `koanf:"workspace_bytes_per_day"`
	// SendConcurrency is how many send transactions the backend runs at
	// once, across the deployment: each holds one of the pool's connections.
	SendConcurrency int `koanf:"send_concurrency"`
	// MaxSendsInProgress is how many sends the backend checks, encodes and
	// stores at once, across the deployment, before their transactions: each holds its
	// pieces several times over in memory meanwhile, and a send past it waits.
	MaxSendsInProgress int `koanf:"max_sends_in_progress"`
	// SyncAfter is how long after a send its source syncs, and the least
	// time between two of its syncs; SyncAfterPerMillionRows adds this much
	// per million rows of its table, since every merge rewrites it.
	SyncAfter               time.Duration `koanf:"sync_after"`
	SyncAfterPerMillionRows time.Duration `koanf:"sync_after_per_million_rows"`
	// MaxBatchesPerSync, MaxPiecesPerSync and MaxBytesPerSync bound one
	// sync's read of a source (events.ReadBudget). The bytes are estimated:
	// a batch's, plus each piece's padding and parsed fields.
	MaxBatchesPerSync int   `koanf:"max_batches_per_sync"`
	MaxPiecesPerSync  int64 `koanf:"max_pieces_per_sync"`
	MaxBytesPerSync   int64 `koanf:"max_bytes_per_sync"`
	// MaxExtracted is how many pieces a source's own document set holds, the
	// newest received, at every commit; at most
	// foundry.documents.max_per_stream.
	MaxExtracted int `koanf:"max_extracted"`
	// MaxSystemUSDPerSourceMonth is what work no person started may spend
	// extracting one source's pieces in a UTC month, and
	// MaxSystemUSDPerWorkspaceMonth what it may spend on all of a
	// workspace's sources together (Foundry.SetAllowances).
	MaxSystemUSDPerSourceMonth    float64 `koanf:"max_system_usd_per_source_month"`
	MaxSystemUSDPerWorkspaceMonth float64 `koanf:"max_system_usd_per_workspace_month"`
}

// SetAllowances maps a connector kind to what work no person started
// (refreshes, and extracts no one asked for) may spend in a UTC month
// extracting the documents of the sets that kind owns: on each set, and on
// all of a workspace's sets of the kind together. Every event source's kind
// (model.TakesPieces) has the API sources' allowance, and the store counts
// their sets together as one kind's. A kind it leaves out has no allowance;
// its sets draw on the graph's budget alone (GraphConfig.MonthBudget).
func (f Foundry) SetAllowances() map[string]model.FoundrySetAllowance {
	sources := model.FoundrySetAllowance{
		SetMicros:       int64(math.Round(f.Events.MaxSystemUSDPerSourceMonth * 1e6)),
		WorkspaceMicros: int64(math.Round(f.Events.MaxSystemUSDPerWorkspaceMonth * 1e6)),
	}
	out := map[string]model.FoundrySetAllowance{}
	for _, kind := range model.PieceKinds() {
		out[kind] = sources
	}
	return out
}

// MaxEventSendBytes bounds foundry.events.max_send_bytes: a send is held
// whole while it is checked, encoded and stored, and travels in one gRPC
// request, so it stays within gRPC's default 4 MiB message.
const MaxEventSendBytes = 4 << 20

// MinEventBytesPerSync bounds foundry.events.max_bytes_per_sync from below:
// a sync's read always takes its first batch, so its budget must hold
// several of the largest sends.
const MinEventBytesPerSync = 8 << 20

func (e EventsConfig) Validate() error {
	for _, v := range []struct {
		name  string
		value int64
	}{
		{"max_sources_per_workspace", int64(e.MaxSourcesPerWorkspace)}, {"max_tokens_per_source", int64(e.MaxTokensPerSource)},
		{"max_pieces_per_send", int64(e.MaxPiecesPerSend)}, {"max_send_bytes", int64(e.MaxSendBytes)},
		{"max_piece_bytes", int64(e.MaxPieceBytes)}, {"max_fields", int64(e.MaxFields)},
		{"source_sends_per_second", int64(e.SourceSendsPerSecond)}, {"source_sends_burst", int64(e.SourceSendsBurst)},
		{"workspace_sends_per_second", int64(e.WorkspaceSendsPerSecond)}, {"workspace_sends_burst", int64(e.WorkspaceSendsBurst)},
		{"workspace_pieces_per_day", e.WorkspacePiecesPerDay}, {"workspace_bytes_per_day", e.WorkspaceBytesPerDay},
		{"send_concurrency", int64(e.SendConcurrency)}, {"sync_after", int64(e.SyncAfter)},
		{"max_sends_in_progress", int64(e.MaxSendsInProgress)},
		{"sync_after_per_million_rows", int64(e.SyncAfterPerMillionRows)},
		{"max_batches_per_sync", int64(e.MaxBatchesPerSync)}, {"max_pieces_per_sync", e.MaxPiecesPerSync},
		{"max_bytes_per_sync", e.MaxBytesPerSync}, {"max_extracted", int64(e.MaxExtracted)},
	} {
		if v.value <= 0 {
			return fmt.Errorf("foundry.events.%s must be positive", v.name)
		}
	}
	for _, v := range []struct {
		name string
		usd  float64
	}{
		{"max_system_usd_per_source_month", e.MaxSystemUSDPerSourceMonth},
		{"max_system_usd_per_workspace_month", e.MaxSystemUSDPerWorkspaceMonth},
	} {
		// Spend is counted in whole millionths of a dollar (SetAllowances),
		// so the amount must round to at least one and fit an int64: this
		// also refuses NaN and the infinities.
		if micros := math.Round(v.usd * 1e6); !(micros >= 1 && micros < math.MaxInt64) {
			return fmt.Errorf("foundry.events.%s must be positive: at least a millionth of a dollar", v.name)
		}
	}
	switch {
	case e.MaxPieceBytes > e.MaxSendBytes || e.MaxSendBytes > MaxEventSendBytes:
		return fmt.Errorf("foundry.events max_piece_bytes must be at most max_send_bytes, and max_send_bytes at most %d", MaxEventSendBytes)
	case e.MaxBytesPerSync < MinEventBytesPerSync:
		return fmt.Errorf("foundry.events.max_bytes_per_sync must be at least %d", MinEventBytesPerSync)
	}
	// The MCP joins send URLs onto the door's origin in whatever role reads
	// it, so it is checked wherever the config loads.
	public := e.Endpoint.PublicURL
	if public == "" {
		return nil
	}
	origin, err := validatedApplicationOrigin(public)
	switch {
	case err != nil:
		return fmt.Errorf("foundry.events.endpoint.public_url: %w", err)
	case origin != public:
		return fmt.Errorf("foundry.events.endpoint.public_url %q must be an origin, such as https://ingest.helix-db.com, with no path", public)
	}
	return nil
}

// ConnectorsConfig holds the AES-256 keys that seal connector
// credentials. An empty CurrentKey turns connectors off; the previous key is
// kept while rows sealed under it remain.
type ConnectorsConfig struct {
	CurrentKeyID  string `koanf:"current_key_id"`
	CurrentKey    string `koanf:"current_key"`
	PreviousKeyID string `koanf:"previous_key_id"`
	PreviousKey   string `koanf:"previous_key"`
	// AllowPrivateHosts lets database connectors dial loopback and private
	// addresses. Local installs only: hosted, it would open the host's own network to customers.
	AllowPrivateHosts bool `koanf:"allow_private_hosts"`
	// S3RoleARN is the foundry-connector role customers' S3 roles trust; the
	// backend and sync worker chain through it. Empty turns IAM role access
	// off, leaving access keys.
	S3RoleARN string `koanf:"s3_role_arn"`
	// SignInReturnTo are the site callbacks a connector sign-in may return
	// to, such as https://foundry.helix-db.com/connect/callback; each must
	// also be a redirect URI the broker (WorkOS) lists. Empty refuses every
	// sign-in.
	SignInReturnTo []string `koanf:"sign_in_return_to"`
	// GitHubAppInstallURL installs the GitHub App that signed-in GitHub
	// connectors read through, on an account or organization, for its private
	// repositories.
	GitHubAppInstallURL string `koanf:"github_app_install_url"`
}

var iamRoleARN = regexp.MustCompile(`^arn:aws:iam::\d{12}:role/[\w+=,.@/-]+$`)

// Enabled reports whether connector credentials can be sealed.
func (c ConnectorsConfig) Enabled() bool { return c.CurrentKey != "" }

func (c ConnectorsConfig) validate() error {
	if c.S3RoleARN != "" && !iamRoleARN.MatchString(c.S3RoleARN) {
		return fmt.Errorf("foundry.connectors.s3_role_arn must be an IAM role ARN, like arn:aws:iam::123456789012:role/name")
	}
	// The broker matches a sign-in's return_to to its redirect URIs exactly,
	// and with no query string.
	for _, callback := range c.SignInReturnTo {
		u, err := url.Parse(callback)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("foundry.connectors.sign_in_return_to %q must be an absolute URL with no query, such as "+
				"https://foundry.helix-db.com/connect/callback", callback)
		}
	}
	if install := c.GitHubAppInstallURL; install != "" {
		if u, err := url.Parse(install); err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("foundry.connectors.github_app_install_url %q must be an https URL", install)
		}
	}
	if !c.Enabled() && c.CurrentKeyID == "" && c.PreviousKeyID == "" && c.PreviousKey == "" {
		return nil
	}
	if err := validateAESKey("foundry.connectors", "current", c.CurrentKeyID, c.CurrentKey, true); err != nil {
		return err
	}
	if err := validateAESKey("foundry.connectors", "previous", c.PreviousKeyID, c.PreviousKey, false); err != nil {
		return err
	}
	if c.PreviousKeyID != "" && c.PreviousKeyID == c.CurrentKeyID {
		return fmt.Errorf("foundry.connectors current and previous key ids must differ")
	}
	return nil
}

// Billing is Helix Foundry's plan catalog and checkout return
// page. A plan with no Autumn plan is not sold; with none sold Foundry billing
// is off.
type Billing struct {
	// Plans in rank order. The first is Free, which no Autumn plan grants. The
	// sold plans must share one Autumn group of their own, so attaching one
	// replaces another; a plan in helix_base's group (no group) replaces
	// helix_base and takes the helix_credits balance with it.
	Plans []PlanConfig `koanf:"plans"`
	// ReturnURL is the Foundry page Stripe Checkout sends the customer back to.
	ReturnURL string `koanf:"return_url"`
}

// PlanConfig is one plan: the connector kinds it allows and how often
// its connectors sync and its graphs refresh.
type PlanConfig struct {
	Code         string          `koanf:"code"`
	DisplayName  string          `koanf:"display_name"`
	AutumnPlanID string          `koanf:"autumn_plan_id"`
	Kinds        []string        `koanf:"kinds"`
	Sync         SyncRulesConfig `koanf:"sync"`
}

// SyncRulesConfig is how often a plan's connectors sync and how.
type SyncRulesConfig struct {
	// Every is the interval a connector gets unless its owner picks a longer one.
	Every time.Duration `koanf:"every"`
	// Shortest is the shortest interval an owner may pick.
	Shortest time.Duration `koanf:"shortest"`
	// Capture lists the methods allowed: full, cursor, events, log.
	Capture []string `koanf:"capture"`
	// ReconcileEvery is how often a table that takes changes is read in full; 0 when every sync is full.
	ReconcileEvery time.Duration `koanf:"reconcile_every"`
	// RefreshEvery is the least time between two refreshes of one ontology.
	RefreshEvery time.Duration `koanf:"refresh_every"`
}

// CaptureMethods are the capture methods a plan may allow.
var CaptureMethods = []string{"full", "cursor", "events", "log"}

// DefaultPlans is Free, Pro and Max, none of them sold.
func DefaultPlans() []PlanConfig {
	// Free has the SaaS kinds and the pushed kinds, event sources (API
	// sources and Clay sources) and SharePoint Server, whose rows Helix holds.
	free := []string{"stripe", "workos", "posthog", "github", "linear", "calcom", "granola", "slack", "notion", "google", "databuddy", "attio", "events", "clay", "salesforce", "atlassian", "microsoft365", "powerbi", "hubspot", "shopify", "klaviyo", "meta_ads", "google_ads", "microsoft_ads", "amazon_seller", "paypal", "mollie", "triple_whale", "sevdesk", "dealhub", "apollo", "sharepoint_server"}
	every := append(slices.Clone(free), "postgres", "mysql", "s3", "sqlserver", "snowflake", "bigquery", "clickhouse", "mongodb", "oracle", "redshift", "databricks", "sap_hana", "convex", "rest")
	return []PlanConfig{
		{Code: "free", DisplayName: "Free", Kinds: free, Sync: SyncRulesConfig{
			Every: 24 * time.Hour, Shortest: 24 * time.Hour, Capture: []string{"full"}, RefreshEvery: 24 * time.Hour}},
		{Code: "pro", DisplayName: "Pro", Kinds: every, Sync: SyncRulesConfig{
			Every: time.Hour, Shortest: time.Hour, Capture: []string{"full", "cursor", "events"},
			ReconcileEvery: 24 * time.Hour, RefreshEvery: time.Hour}},
		{Code: "max", DisplayName: "Max", Kinds: every, Sync: SyncRulesConfig{
			Every: 15 * time.Minute, Shortest: 15 * time.Minute, Capture: []string{"full", "cursor", "events", "log"},
			ReconcileEvery: 24 * time.Hour, RefreshEvery: 15 * time.Minute}},
	}
}

// Enabled reports whether any Foundry plan is sold.
func (c Billing) Enabled() bool {
	return slices.ContainsFunc(c.Plans, func(p PlanConfig) bool { return p.AutumnPlanID != "" })
}

func (c Billing) validate() error {
	if len(c.Plans) == 0 {
		return fmt.Errorf("billing.autumn.foundry.plans needs at least the Free plan")
	}
	if c.Plans[0].AutumnPlanID != "" {
		return fmt.Errorf("billing.autumn.foundry.plans[0] is Free and must have no autumn_plan_id")
	}
	codes, autumnIDs := map[string]bool{}, map[string]bool{}
	for i, p := range c.Plans {
		field := fmt.Sprintf("billing.autumn.foundry.plans[%d]", i)
		switch {
		case p.Code == "" || p.DisplayName == "":
			return fmt.Errorf("%s needs a code and a display_name", field)
		case codes[p.Code]:
			return fmt.Errorf("%s repeats code %q", field, p.Code)
		case p.AutumnPlanID != "" && autumnIDs[p.AutumnPlanID]:
			return fmt.Errorf("%s repeats autumn_plan_id %q", field, p.AutumnPlanID)
		}
		codes[p.Code], autumnIDs[p.AutumnPlanID] = true, p.AutumnPlanID != ""
		if err := p.Sync.validate(field + ".sync"); err != nil {
			return err
		}
	}
	if !c.Enabled() {
		return nil
	}
	return validatePageURL("billing.autumn.foundry.return_url", c.ReturnURL)
}

func (r SyncRulesConfig) validate(field string) error {
	switch {
	case r.Every <= 0 || r.Shortest <= 0 || r.Shortest > r.Every:
		return fmt.Errorf("%s needs every and shortest above zero, shortest at most every", field)
	case r.ReconcileEvery != 0 && r.ReconcileEvery < r.Every:
		return fmt.Errorf("%s.reconcile_every must be 0 or at least every", field)
	case r.RefreshEvery <= 0:
		return fmt.Errorf("%s.refresh_every must be above zero", field)
	case !slices.Contains(r.Capture, "full"):
		return fmt.Errorf("%s.capture must include full", field)
	}
	for _, c := range r.Capture {
		if !slices.Contains(CaptureMethods, c) {
			return fmt.Errorf("%s.capture %q is not one of %v", field, c, CaptureMethods)
		}
	}
	return nil
}

// ServiceGRPCConfig is the per-service gRPC listener.
type ServiceGRPCConfig struct {
	// Listen is the bind address (e.g. ":50061").
	Listen string `koanf:"listen"`
	// MaxRecvMsgMB caps incoming message size.
	MaxRecvMsgMB int `koanf:"max_recv_msg_mb"`
}

// ServiceHTTPConfig is a service's or worker's HTTP listener, for /healthz,
// /readyz and /metrics.
type ServiceHTTPConfig struct {
	// Listen is the bind address (e.g. ":8081").
	Listen string `koanf:"listen"`
}

// BackendClientConfig is where a service reaches the process serving
// Foundry's API.
type BackendClientConfig struct {
	// Address is its gRPC address (e.g. "localhost:50063").
	Address string `koanf:"address"`
}

// ReadClient is where the API reaches foundry-read; with no address its
// graph reads are Unavailable.
type ReadClient struct {
	// Address is its gRPC address (e.g. "foundry-read:50068").
	Address string `koanf:"address"`
}

func validateAESKey(prefix, name, id, encoded string, required bool) error {
	if !required && id == "" && encoded == "" {
		return nil
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`).MatchString(id) {
		return fmt.Errorf("%s %s key id is invalid", prefix, name)
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(decoded) != 32 {
		return fmt.Errorf("%s %s key must decode to exactly 32 bytes", prefix, name)
	}
	return nil
}

func validatedApplicationOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return "", fmt.Errorf("%q is not an absolute origin", raw)
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%q must contain only scheme and authority", raw)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "localhost") {
		return "", fmt.Errorf("%q must use HTTPS except for localhost development", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// validatePageURL guards a website page a provider redirects the customer to.
// The query must be empty: the billing system adds its own to the page it returns to.
func validatePageURL(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return fmt.Errorf("%s %q is not an absolute URL", field, raw)
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("%s %q must not contain user info, a query, or a fragment", field, raw)
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "localhost") {
		return fmt.Errorf("%s %q must use HTTPS except for localhost development", field, raw)
	}
	return nil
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
	// With no plan sold every workspace is on the first, Free: locally that
	// one plan is everything, so no connector is behind a plan.
	plans := c.Billing.Plans
	if len(plans) != 1 || plans[0].AutumnPlanID != "" {
		return fmt.Errorf("local mode sells no plan: billing.autumn.foundry.plans must be one plan with no autumn_plan_id")
	}
	// Clay sends only through the foundry-events door, a hosted role an
	// install hasn't (below), so a local plan needs every kind but Clay
	// (cmd/foundry/foundry.yaml's leaves it out).
	defaults := DefaultPlans()
	for _, kind := range defaults[len(defaults)-1].Kinds {
		if kind != model.ConnectorKindClay && !slices.Contains(plans[0].Kinds, kind) {
			return fmt.Errorf("local mode's plan must allow every connector kind; it lacks %q", kind)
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

// graphFloorError says which of foundry.graph's lease and retry_backoff are
// under twice helix_timeout_secs, both at once when both are, and the least
// each may be.
func (c *Config) graphFloorError(g GraphConfig) error {
	floor := g.GraphRetryFloor()
	var under, raise []string
	for _, v := range []struct {
		key, env, what string
		value          time.Duration
	}{
		{"lease", "FOUNDRY_GRAPH_LEASE", "the lease", g.Lease},
		{"retry_backoff", "FOUNDRY_GRAPH_RETRY_BACKOFF", "the backoff", g.RetryBackoff},
	} {
		if v.value < floor {
			under = append(under, fmt.Sprintf("foundry.graph.%s%s is %s", v.key, c.localName(" ("+v.env+")"), v.value))
			raise = append(raise, v.what)
		}
	}
	return fmt.Errorf("%s, under twice helix_timeout_secs%s (%ds): raise %s to at least %s, or lower the timeout",
		strings.Join(under, " and "), c.localName(" (FOUNDRY_GRAPH_HELIX_TIMEOUT_SECS)"), g.HelixTimeoutSecs,
		strings.Join(raise, " and "), floor)
}

// validateRoles checks that every role the process runs has its listeners,
// its sidecar and its own settings.
func (c *Config) validateRoles(roles Roles) error {
	f := c.Foundry
	if roles.Read {
		r := f.Read
		switch {
		case r.GRPC.Listen == "" || r.HTTP.Listen == "":
			return fmt.Errorf("foundry.read grpc.listen and http.listen must be set when 'foundry-read' is in services")
		case r.AgentAddr == "":
			return fmt.Errorf("foundry.read.agent_addr must be set when 'foundry-read' is in services")
		case !loopback(r.AgentAddr):
			return fmt.Errorf("foundry.read.agent_addr must be a loopback address, not %q: model keys reach the agent in plaintext", r.AgentAddr)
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
		g := f.Graph
		switch err := f.Heal.Validate(); {
		case err != nil:
			return err
		case g.Agent.Addr == "" || !loopback(g.Agent.Addr):
			return fmt.Errorf("foundry.graph.agent.addr must be a loopback address when 'foundry-heal-worker' is in tasks: it audits on the graph worker's sidecar")
		case g.HelixTimeoutSecs < 1:
			return fmt.Errorf("foundry.graph.helix_timeout_secs must be positive when 'foundry-heal-worker' is in tasks")
		}
	}
	if roles.SyncWorker {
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
	}
	if roles.DocumentWorker {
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
	}
	if roles.OntologyWorker {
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
	}
	if roles.GraphWorker {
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
		case g.PollInterval <= 0 || g.Lease <= 0 || g.Concurrency < 1 || g.Timeout <= 0 || g.MaxAttempts < 1 || g.ShutdownDrain <= 0:
			return fmt.Errorf("foundry.graph poll_interval, lease, concurrency, timeout, max_attempts and shutdown_drain must be positive")
		case g.HelixTimeoutSecs < 1 || g.ChunkRows < 1 || g.DocumentsInFlight < 1:
			return fmt.Errorf("foundry.graph helix_timeout_secs, chunk_rows and documents_in_flight must be positive")
		case g.Lease < g.GraphRetryFloor() || g.RetryBackoff < g.GraphRetryFloor():
			// An attempt stops writing a Helix timeout before its lease could lapse (the rest is its time between
			// renewals), and a retry reads the store once a write that timed out has committed or not.
			return c.graphFloorError(g)
		case g.MaxJobUSD <= 0 || g.MonthlyUSD <= g.MaxJobUSD:
			// Work no person started stops max_job_usd short of the month: at or below it, none would run.
			return fmt.Errorf("foundry.graph max_job_usd must be positive and monthly_usd above max_job_usd")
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
		a := f.Agent
		switch {
		case a.HTTP.Listen == "":
			return fmt.Errorf("foundry.agent.http.listen must be set when 'foundry-agent-worker' is in tasks")
		case a.PollInterval <= 0 || a.Lease < 30*time.Second || a.Concurrency < 1 || a.MaxAttempts < 1 || a.RetryBackoff <= 0 || a.Defer <= 0:
			return fmt.Errorf("foundry.agent poll_interval, concurrency, max_attempts, retry_backoff and defer must be positive, and lease at least 30s")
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
		a := f.Automations
		switch {
		case a.HTTP.Listen == "":
			return fmt.Errorf("foundry.automations.http.listen must be set when 'foundry-automation-worker' is in tasks")
		case a.PollInterval <= 0 || a.Lease < MinAutomationLease || a.MaxAttempts < 1 || a.RetryBackoff <= 0 || a.Settle <= 0 || a.WatchEvery <= 0 ||
			a.WatchBatch < 1 || a.FailureBackoff <= 0 || a.StepWait <= 0:
			return fmt.Errorf("foundry.automations poll_interval, max_attempts, retry_backoff, settle, watch_every, watch_batch, failure_backoff and step_wait must be positive, and lease at least %s (twice an action step's timeout)", MinAutomationLease)
		}
	}
	// The API reads and saves the setting; the workers and foundry-read
	// make the model calls.
	if roles.modelCalls() || roles.API {
		if err := f.AI.validate(c.Host.Local, roles.modelCalls()); err != nil {
			return err
		}
	}
	if p := f.AI.Probe; roles.AskWorker && f.Agent.Enabled && p.Lease < p.Timeout+AIProbeOverhead+AIToolCheckTimeout {
		return fmt.Errorf("foundry.ai.probe.lease %s must be at least its timeout %s plus %s, and %s for Founder's tool check while foundry.agent is on",
			p.Lease, p.Timeout, AIProbeOverhead, AIToolCheckTimeout)
	}
	if roles.API && f.Ontology.PerHour < 1 {
		return fmt.Errorf("foundry.ontology.per_hour must be positive")
	}
	if (roles.API || roles.OntologyWorker || roles.NotifyWorker) && f.Ontology.AnswerDays < 1 {
		return fmt.Errorf("foundry.ontology.answer_days must be positive")
	}
	if roles.OntologyWorker && f.Ontology.MaxQuestionRounds < 1 {
		return fmt.Errorf("foundry.ontology.max_question_rounds must be positive")
	}
	if roles.OntologyWorker && f.Ontology.Concurrency < 1 {
		return fmt.Errorf("foundry.ontology.concurrency must be positive")
	}
	if roles.EnrichmentWorker {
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
	}
	return nil
}

// Defaults is every Foundry setting's default; a host loads its file and
// environment over them.
func Defaults() Config {
	return Config{Foundry: Foundry{Sync: SyncConfig{
		HTTP:                   ServiceHTTPConfig{Listen: ":8097"},
		PollInterval:           5 * time.Second,
		Lease:                  2 * time.Minute,
		Timeout:                2 * time.Hour,
		Concurrency:            1,
		MaxRunningPerWorkspace: 1,
		MaxAttempts:            3,
		MaxRowsPerTable:        2_000_000,
		MaxTableBytes:          2 << 30,
		MaxSourceBytes:         2 << 30,
		MaxConnectorBytes:      20 << 30,
		SchedulePoll:           30 * time.Second,
		ScheduleBatch:          100,
		ReplacedSnapshotGrace:  time.Hour,
		ChangeRetention:        30 * 24 * time.Hour,
		RefreshPoll:            30 * time.Second,
	}, Events: EventsConfig{
		Endpoint: EventsEndpointConfig{
			GRPC:         ServiceGRPCConfig{Listen: ":50069"},
			HTTP:         ServiceHTTPConfig{Listen: ":8101"},
			Backend:      BackendClientConfig{Address: "localhost:50063"},
			MaxBodyBytes: 2 << 20,
			// Above one workspace's 20 sends a second (burst 50).
			AddressRequestsPerSecond: 50,
			AddressBurstRequests:     100,
			AddressMaxInFlight:       8, // a quarter of the places, half the bytes
			RequestsPerSecond:        200,
			BurstRequests:            400,
			MaxInFlight:              32,
			MaxBytesInFlight:         32 << 20,
			ValidatedFor:             30 * time.Second,
			// Slack sends every install's events from a few addresses, so
			// one address may take half of a pod's room.
			Slack: DoorGateConfig{
				AddressRequestsPerSecond: 100,
				AddressBurstRequests:     200,
				AddressMaxInFlight:       32,
				RequestsPerSecond:        200,
				BurstRequests:            400,
				MaxInFlight:              64,
				MaxBytesInFlight:         64 << 20,
			},
			// Channel messages come in bursts: 400 a second, 16 held, 32
			// MiB of bodies.
			SlackFeed: DoorGateConfig{
				AddressRequestsPerSecond: 200,
				AddressBurstRequests:     400,
				AddressMaxInFlight:       8,
				RequestsPerSecond:        400,
				BurstRequests:            800,
				MaxInFlight:              16,
				MaxBytesInFlight:         32 << 20,
			},
			// Replies in threads: 100 a second, 8 held; their bytes are
			// bound by their places alone (8 of the largest body).
			SlackReply: DoorGateConfig{
				AddressRequestsPerSecond: 50,
				AddressBurstRequests:     100,
				AddressMaxInFlight:       4,
				RequestsPerSecond:        100,
				BurstRequests:            200,
				MaxInFlight:              8,
				MaxBytesInFlight:         8 * SlackEventsBodyBytes,
			},
			// Linked installs call from their owners' machines, each a few
			// calls a minute: 64 held, 16 of the largest bodies each.
			Relay: DoorGateConfig{
				AddressRequestsPerSecond: 10,
				AddressBurstRequests:     20,
				AddressMaxInFlight:       4,
				RequestsPerSecond:        200,
				BurstRequests:            400,
				MaxInFlight:              64,
				MaxBytesInFlight:         16 * MaxSlackRelayCallBytes,
			},
			RelayMaxWaiting: 512,
		},
		MaxSourcesPerWorkspace:     20,
		MaxTokensPerSource:         10,
		MaxPiecesPerSend:           500,
		MaxSendBytes:               1 << 20,
		MaxPieceBytes:              256 << 10,
		MaxFields:                  200,
		SourceSendsPerSecond:       5,
		SourceSendsBurst:           20,
		WorkspaceSendsPerSecond:    20,
		WorkspaceSendsBurst:        50,
		WorkspacePiecesPerDay:      200_000,
		WorkspaceBytesPerDay:       1 << 30,
		SendConcurrency:            8,
		MaxSendsInProgress:         16,
		SyncAfter:                  time.Minute,
		SyncAfterPerMillionRows:    10 * time.Minute,
		MaxBatchesPerSync:          1000,
		MaxPiecesPerSync:           50_000,
		MaxBytesPerSync:            128 << 20,
		MaxExtracted:               500,
		MaxSystemUSDPerSourceMonth: 5,
		// Half the system share of a graph month of monthly_usd 50 less
		// max_job_usd 10, so API sources leave the rest to other documents.
		MaxSystemUSDPerWorkspaceMonth: 20,
	}, Ontology: OntologyConfig{
		HTTP:         ServiceHTTPConfig{Listen: ":8098"},
		PollInterval: 5 * time.Second,
		Lease:        2 * time.Minute,
		Timeout:      15 * time.Minute,
		MaxAttempts:  3,
		MaxTables:    200,
		PerHour:      10,
		AnswerDays:   7,
		// PlanAdvice is 30 calls a person an hour and $1 a workspace a
		// month: one cheap call per settled goal and sources.
		PlanAdvice: CompanyResearchConfig{PerUserPerHour: 30, MonthlyUSD: 1},
		// MaxQuestionRounds is 3: a draft rarely needs more, and a fourth
		// ask means the goal is too thin to draft from.
		MaxQuestionRounds: 3,
		// Concurrency is 1: hosted, each replica's agent sidecar is sized for
		// one draft at a time.
		Concurrency: 1,
		// Limits fit the 15m timeout with AgentAttemptMargin to spare; a
		// deployment that lets turns run longer raises both.
		Agent: AgentConfig{
			Addr:         "127.0.0.1:50051",
			WorkDir:      "/work",
			Limits:       AgentLimits{MaxUSD: 10, MaxSteps: 200, MaxWallSecs: 600},
			MaxWorkBytes: 6 << 30,
			// What one attempt may use: a retry finds its files, and the
			// volume holds no more than an attempt's.
			CacheKeepBytes: 6 << 30,
		},
	}, AI: AIConfig{
		// Claude alone, unless a deployment offers more kinds once its
		// agent image calls them.
		Kinds:       []string{"anthropic"},
		CallTimeout: 10 * time.Minute,
		Probe: AIProbe{
			PollInterval: 2 * time.Second, Timeout: 2 * time.Minute, Lease: 5 * time.Minute, PerHour: 10, MaxAttempts: 3,
		},
	}, Documents: DocumentsConfig{
		MaxBytes:        1 << 20,
		MaxTableBytes:   3 << 20,
		MaxPDFBytes:     3 << 20,
		MediaTypes:      model.FoundryMediaTypes(),
		MaxPerWorkspace: 200,
		MaxPerStream:    MaxDocumentsPerStream,
		UploadTTL:       15 * time.Minute,
		Worker: DocumentWorkerConfig{
			PollInterval: 5 * time.Second,
			Lease:        5 * time.Minute,
			Timeout:      5 * time.Minute,
			MaxPages:     150,
			RetryBackoff: time.Minute,
		},
		DeepRead: DeepReadConfig{MonthlyUSD: 10, Concurrency: 4, MaxPageOutputTokens: 4096, Timeout: 30 * time.Minute},
	}, Graph: GraphConfig{
		HTTP:              ServiceHTTPConfig{Listen: ":8099"},
		PollInterval:      5 * time.Second,
		Lease:             2 * time.Minute,
		Concurrency:       1,
		Timeout:           2 * time.Hour,
		MaxAttempts:       5,
		RetryBackoff:      2 * time.Minute,
		ShutdownDrain:     90 * time.Second,
		Agent:             GraphAgentConfig{Addr: "127.0.0.1:50051", WorkDir: "/work", MaxWorkBytes: 6 << 30, CacheKeepBytes: 6 << 30},
		HelixTimeoutSecs:  60,
		ChunkRows:         1000,
		DocumentsInFlight: 4,
		MaxJobUSD:         20,
		MonthlyUSD:        100,
		RetainLoads:       5,
		DeleteBatch:       1000,
		Apply:             true,
		RebuildEvery:      7 * 24 * time.Hour,
	}, Read: ReadConfig{
		GRPC:      ServiceGRPCConfig{Listen: ":50068", MaxRecvMsgMB: 16},
		HTTP:      ServiceHTTPConfig{Listen: ":8100"},
		AgentAddr: "127.0.0.1:50051",
	}, Ask: AskConfig{
		HTTP:             ServiceHTTPConfig{Listen: ":8100"},
		PollInterval:     time.Second,
		Lease:            3 * time.Minute,
		Concurrency:      4,
		MaxAttempts:      2,
		RetryBackoff:     10 * time.Second,
		Defer:            15 * time.Second,
		Agent:            AskAgentConfig{Addr: "127.0.0.1:50051"},
		HelixTimeoutSecs: 30,
		MaxUSD:           0.5,
		MaxSteps:         20,
		MaxWallSecs:      240,
		MaxReads:         12,
		ReadWallMS:       5000,
		ReadScanEntities: 20000,
		MonthlyUSD:       30,
		MaxRunning:       2,
		PerHour:          30,
		// A third of the workspace's: several grantees can ask in the same
		// month, and none of them can spend it all.
		GranteeMonthlyUSD: 10,
		GranteePerHour:    10,
	}, Enrichment: EnrichmentConfig{
		HTTP:                 ServiceHTTPConfig{Listen: ":8100"},
		Provider:             EnrichmentFake,
		BaseURL:              "https://api.context.dev/v1",
		MinScore:             90,
		Concurrency:          48,
		MaxRunning:           3,
		ClaimWait:            5 * time.Minute,
		LoadWait:             time.Hour,
		Grace:                2 * time.Minute,
		MonthlyCreditsMax:    100_000,
		GlobalMonthlyCredits: 300_000,
		RawRetentionDays:     90,
		NotFoundDays:         90,
		PollInterval:         5 * time.Second,
		Lease:                2 * time.Minute,
		MaxPeople:            2_000_000,
	}, Notify: NotifyConfig{
		PollInterval:   30 * time.Second,
		FollowUpAfter:  24 * time.Hour,
		FollowUpWindow: 72 * time.Hour,
		MaxAttempts:    5,
	}, Onboarding: OnboardingConfig{
		Research: CompanyResearchConfig{PerUserPerHour: 20, MonthlyUSD: 2},
	}, Audit: AuditConfig{
		Retention: 365 * 24 * time.Hour,
	}, Reminders: RemindersConfig{
		MaxNewPerHour:          300,
		MaxNewPerClientPerHour: 5,
		GapDays:                []int{7, 14, 28},
		MinGapDays:             7,
	}, Heal: HealConfig{
		PollInterval: time.Minute,
		Every:        24 * time.Hour,
		RetryAfter:   15 * time.Minute,
		Lease:        2 * time.Minute,
	}, Dashboards: DashboardsConfig{
		PublicEnabled: true,
	}, Agent: AssistantConfig{
		HTTP:              ServiceHTTPConfig{Listen: ":8102"},
		PollInterval:      time.Second,
		Lease:             time.Minute,
		Concurrency:       4,
		MaxAttempts:       3,
		RetryBackoff:      10 * time.Second,
		Defer:             15 * time.Second,
		MaxUSD:            0.5,
		MaxSteps:          20,
		MaxWallSecs:       240,
		PerHour:           30,
		MonthlyUSD:        30,
		MaxRunning:        2,
		ContextTokens:     100_000,
		MaxPendingActions: 3,
	}, Automations: AutomationsConfig{
		HTTP:               ServiceHTTPConfig{Listen: ":8103"},
		PollInterval:       5 * time.Second,
		Lease:              5 * time.Minute,
		MaxAttempts:        3,
		RetryBackoff:       30 * time.Second,
		Settle:             2 * time.Minute,
		WatchEvery:         30 * time.Second,
		WatchBatch:         200,
		MaxPerWorkspace:    50,
		RunsPerDay:         200,
		MonthlyUSD:         20,
		MaxUSD:             0.5,
		MaxRunning:         2,
		PauseAfterFailures: 3,
		FailureBackoff:     5 * time.Minute,
		StepWait:           5 * time.Second,
	}, Slack: SlackConfig{
		HTTP:         ServiceHTTPConfig{Listen: ":8104"},
		PollInterval: time.Second,
		Lease:        MinSlackLease,
		Concurrency:  16,
		MaxAttempts:  5,
		RetryBackoff: 10 * time.Second,
		APIShare:     0.5,
		BusyWait:     15 * time.Minute,
		Retention: SlackRetentionConfig{
			Threads: MaxSlackThreadRetention,
			Intake:  7 * 24 * time.Hour,
			Replies: 7 * 24 * time.Hour,
		},
		Feed: SlackFeedConfig{
			Spacing:           2 * time.Minute,
			ReadBudget:        SlackFeedReadBudget{Rows: 50_000, Bytes: 64 << 20},
			MaxBufferedRows:   200_000,
			BackendInFlight:   8,
			DirectoryEvery:    time.Hour,
			RedocumentEvery:   24 * time.Hour,
			CloseAt:           10 * time.Minute,
			GapThreadLookback: 24 * time.Hour,
			OrphanRetention:   7 * 24 * time.Hour,
		},
		Follow: SlackFollowConfig{Window: 24 * time.Hour},
		// Slack's pace for apps outside its Marketplace.
		Backfill: SlackBackfillConfig{
			HistoryPerMinute: 1,
			RepliesPerMinute: 1,
			PageLimit:        15,
			RepliesDays:      30,
			GapCallsPerDay:   60,
			MaxAttempts:      5,
			RetryBackoff:     time.Minute,
			PollInterval:     5 * time.Second,
		},
		Relay: SlackRelayConfig{
			ClaimWait: 20 * time.Second, ClaimPoll: 2 * time.Second, DeliveryTTL: 10 * time.Minute, CallsPerMinute: 60, MaxCallBytes: 64 << 10,
			FeedTTL: 24 * time.Hour, FeedBatch: 500, FeedBatchBytes: 4 << 20, FeedMaxRows: 100_000,
		},
		Bot: SlackBotConfig{PerHour: 120, PerUserPerHour: 20, ProposalTTL: 24 * time.Hour},
	}, Reviews: ReviewsConfig{Advise: ReviewAdviceConfig{
		MonthlyUSD:   10,
		MaxPerLoad:   200,
		CardsPerCall: 5,
	}}, Workflows: WorkflowsConfig{Assess: WorkflowAssessConfig{
		Enabled:      true,
		MonthlyUSD:   20,
		MaxUSD:       1,
		PollInterval: 5 * time.Second,
		Lease:        2 * time.Minute,
		MaxAttempts:  3,
		RetryBackoff: time.Minute,
	}}},
		Billing: Billing{Plans: DefaultPlans()},
	}
}
