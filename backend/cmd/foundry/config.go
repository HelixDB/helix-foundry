package main

import (
	"errors"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"

	foundryconfig "github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/local"
	localmail "github.com/helixdb/helix-foundry/backend/host/local/mail"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// Config is a standalone install's configuration: Foundry's own, under the
// keys every deployment reads it from (foundryconfig.Config), and the
// install's.
type Config struct {
	Foundry foundryconfig.Foundry `koanf:"foundry"`
	Billing BillingConfig         `koanf:"billing"`
	Backend BackendConfig         `koanf:"backend"`

	DB    DBConfig    `koanf:"db"`
	AWS   AWSConfig   `koanf:"aws"`
	Local LocalConfig `koanf:"local"`
	Log   LogConfig   `koanf:"log"`

	// detectedAI is the default found on this machine, set when
	// foundry.ai.default names no provider (load).
	detectedAI *foundryconfig.LiveAIDefault
	// defaultTest is what testing the named default at start found, set
	// when foundry.ai.default names one (load).
	defaultTest *foundryconfig.LiveAIReport
}

// noAI is the foundry.ai.default.provider that means none, and no look for
// one either (FOUNDRY_AI_PROVIDER=none): model work waits for an owner's
// choice.
const noAI = "none"

// BillingConfig holds billing.autumn.foundry: the plan catalog. An install
// sells none, so its one plan is every workspace's.
type BillingConfig struct {
	Autumn struct {
		Foundry foundryconfig.Billing `koanf:"foundry"`
	} `koanf:"autumn"`
}

// BackendConfig holds backend.foundry_read: where the API reaches
// foundry-read, in this process.
type BackendConfig struct {
	FoundryRead foundryconfig.ReadClient `koanf:"foundry_read"`
}

// DBConfig is the install's MySQL database, which it migrates at every start.
type DBConfig struct {
	DSN string `koanf:"dsn"`
}

// AWSConfig is the region S3 requests are signed for; an S3-compatible store
// accepts any.
type AWSConfig struct {
	Region string `koanf:"region"`
}

// LocalConfig is what the install is made of.
type LocalConfig struct {
	// SiteToken is the bearer the Foundry site and the owner's agents send for
	// the owner: at least 32 bytes.
	SiteToken string `koanf:"site_token"`
	// SiteOrigin is where the browser reaches the Foundry site, the site's
	// FOUNDRY_ORIGIN: the links agents are given start here.
	SiteOrigin string `koanf:"site_origin"`
	// HelixURL is the HelixDB every database is queried at, an origin such
	// as http://helix:8080. It keeps no databases apart: every ontology's
	// loads share it.
	HelixURL string `koanf:"helix_url"`
	// S3 is the store snapshots and documents are kept in, unless
	// AzureBlob names one.
	S3 local.S3 `koanf:"s3"`
	// AzureBlob is the Azure storage account they are kept in instead, in
	// the container foundry.sync.data_bucket names.
	AzureBlob AzureBlobConfig `koanf:"azure_blob"`
	// Listen is where the install serves.
	Listen ListenConfig `koanf:"listen"`
	// MCPPort is the port this machine reaches the REST listener on, as
	// local/compose.yaml publishes it on loopback (FOUNDRY_MCP_PORT): the
	// Assistant's helper's pair command names it when it isn't 8081.
	MCPPort int `koanf:"mcp_port"`
	// Relay is Helix's Slack relay, which the owner may link the install to
	// in Connectors › Slack: Slack reaches the install only through it.
	Relay RelayConfig `koanf:"relay"`
	// SecretsDir, when set, is the directory `foundry init-secrets` wrote
	// the install's secrets to: the site token, the store's secret, the
	// database's password (for a db.dsn without one) and the connector key
	// are read from it unless configured otherwise, which wins (or
	// local.aws_secrets names them).
	SecretsDir string `koanf:"secrets_dir"`
	// Team makes the install a team's: people sign in with the customer's
	// identity provider, in one workspace, by role.
	Team TeamConfig `koanf:"team"`
	// AWSSecrets are secrets kept in AWS Secrets Manager, in aws.region.
	AWSSecrets AWSSecretsConfig `koanf:"aws_secrets"`
	// AzureKeyVault are the same secrets kept in Azure Key Vault instead.
	AzureKeyVault AzureKeyVaultConfig `koanf:"azure_key_vault"`
	// Mail is the SMTP server the install emails through: off unless its
	// host is set. Its password is local.secrets_dir's smtp-password or the
	// cloud's smtp_password (local.aws_secrets's or local.azure_key_vault's),
	// never foundry.yaml's or the environment's: local.mail has no field for
	// it.
	Mail localmail.Config `koanf:"mail"`
	// mailPasswordFile is local.secrets_dir's smtp-password, when local.mail
	// signs in with it (fillSecrets found it there, not empty): read again at
	// every send, so a password init-secrets replaced is used at once.
	mailPasswordFile string
}

// TeamConfig is a team install (local.team): its one workspace, who owns
// it, who may sign in, how long a session lasts, and the identity provider.
type TeamConfig struct {
	Enabled bool `koanf:"enabled"`
	// WorkspaceName names the one workspace the install makes.
	WorkspaceName string `koanf:"workspace_name"`
	// OwnerEmails are always owners: never demoted or removed.
	OwnerEmails []string `koanf:"owner_emails"`
	// AllowedDomains are the email domains that may sign in; empty is
	// anyone the identity provider lets in.
	AllowedDomains []string      `koanf:"allowed_domains"`
	SessionIdle    time.Duration `koanf:"session_idle"`
	SessionMax     time.Duration `koanf:"session_max"`
	OIDC           OIDCConfig    `koanf:"oidc"`
}

// OIDCConfig is the customer's identity provider, as they set up the
// Foundry app there.
type OIDCConfig struct {
	Issuer   string `koanf:"issuer"`
	ClientID string `koanf:"client_id"`
	// ClientSecret may be left out for local.aws_secrets.oidc_client_secret.
	ClientSecret string   `koanf:"client_secret"`
	Scopes       []string `koanf:"scopes"`
}

// AWSSecretsConfig names secrets in AWS Secrets Manager (local.aws_secrets):
// the connector key (made and stored once while the secret has no value),
// the identity provider's client secret (read when someone signs in, until
// it is there), the database's credentials as RDS keeps a managed master
// user's ({"username", "password"}; db.dsn then has no password), and the
// SMTP server's password (a plain string, read at every send that signs in).
type AWSSecretsConfig struct {
	ConnectorKey     string `koanf:"connector_key"`
	OIDCClientSecret string `koanf:"oidc_client_secret"`
	DB               string `koanf:"db"`
	SMTPPassword     string `koanf:"smtp_password"`
}

// Any reports whether a names any secret.
func (a AWSSecretsConfig) Any() bool {
	return a.ConnectorKey != "" || a.OIDCClientSecret != "" || a.DB != "" || a.SMTPPassword != ""
}

// AzureKeyVaultConfig names secrets in the Azure Key Vault at URL
// (local.azure_key_vault; https://<vault>.vault.azure.net), the ones
// local.aws_secrets names on AWS, read as the pod's workload identity: the
// connector key (made and stored once while the vault has no such secret),
// the identity provider's client secret (read when someone signs in, until
// it is there), the database's credentials ({"username", "password"}, which
// the install's Terraform writes; db.dsn then has no password), and the SMTP
// server's password (a plain string, read at every send that signs in).
type AzureKeyVaultConfig struct {
	URL              string `koanf:"url"`
	ConnectorKey     string `koanf:"connector_key"`
	OIDCClientSecret string `koanf:"oidc_client_secret"`
	DB               string `koanf:"db"`
	SMTPPassword     string `koanf:"smtp_password"`
}

// names are the secrets a names, not yet opened.
func (a AzureKeyVaultConfig) names() cloudSecrets {
	return cloudSecrets{at: "local.azure_key_vault", connectorKey: a.ConnectorKey, oidcClientSecret: a.OIDCClientSecret, db: a.DB, smtpPassword: a.SMTPPassword}
}

// AzureBlobConfig is the Azure storage account an install on Azure keeps its
// snapshots and documents in (local.azure_blob), reached as the pod's
// workload identity: URL is its blob endpoint,
// https://<account>.blob.core.windows.net. foundry.sync.data_bucket names
// the container, which the install is given rather than makes. Browsers PUT
// documents to it through SAS URLs, so its CORS must let local.site_origin
// PUT with the content-type and x-ms-blob-type headers.
type AzureBlobConfig struct {
	URL string `koanf:"url"`
}

// RelayConfig is Helix's Slack relay (local.relay): its door, whose
// /v1/relay routes the install calls with its link's token, and its site,
// whose /relay/link the owner's browser links the install at. Each is
// Helix's own (helixDoor, helixSite) unless AllowCustomHost, for Helix's
// development stamps and tests, which may use http too.
type RelayConfig struct {
	URL             string `koanf:"url"`
	SiteURL         string `koanf:"site_url"`
	AllowCustomHost bool   `koanf:"allow_custom_host"`
}

// helixDoor and helixSite are Helix's own door and site, which the relay is
// pinned to.
const (
	helixDoor = "https://ingest.helix-db.com"
	helixSite = "https://foundry.helix-db.com"
)

// ListenConfig is the install's listeners: the site and the owner's agents
// call REST, and gRPC and health stay on loopback.
type ListenConfig struct {
	REST   string `koanf:"rest"`
	GRPC   string `koanf:"grpc"`
	Health string `koanf:"health"`
}

type LogConfig struct {
	Format string `koanf:"format"`
	Level  string `koanf:"level"`
}

// defaults are Foundry's own defaults under the install's. An install
// keeps its audit log for ever: its owner decides, not a hosted policy. And
// it has no usage limits: every cap that may be none is (model.NoCap), as
// the machine and the model key are the owner's. What bounds one run or the
// machine stays, in foundry.yaml.
func defaults() Config {
	f := foundryconfig.Defaults()
	f.Foundry.Audit.Retention = 0
	// Every connector but Clay, which sends through the hosted API sources door.
	f.Foundry.Connectors.Kinds = slices.DeleteFunc(foundryconfig.ConnectorKinds(), func(kind string) bool { return kind == model.ConnectorKindClay })
	const noCapUSD = float64(model.NoCap)
	f.Foundry.AI.Probe.PerHour = model.NoCap
	f.Foundry.Agent.PerHour, f.Foundry.Agent.MonthlyUSD = model.NoCap, noCapUSD
	f.Foundry.Ask.PerHour, f.Foundry.Ask.MonthlyUSD = model.NoCap, noCapUSD
	f.Foundry.Ask.GranteePerHour, f.Foundry.Ask.GranteeMonthlyUSD = model.NoCap, noCapUSD
	f.Foundry.Automations.MaxPerWorkspace, f.Foundry.Automations.RunsPerDay, f.Foundry.Automations.MonthlyUSD = model.NoCap, model.NoCap, noCapUSD
	f.Foundry.Documents.MaxPerWorkspace, f.Foundry.Documents.DeepRead.MonthlyUSD = model.NoCap, noCapUSD
	f.Foundry.Graph.MonthlyUSD = noCapUSD
	f.Foundry.Onboarding.Research = foundryconfig.CompanyResearchConfig{PerUserPerHour: model.NoCap, MonthlyUSD: noCapUSD}
	f.Foundry.Ontology.MaxTables, f.Foundry.Ontology.MaxDocumentSets, f.Foundry.Ontology.PerHour = model.NoCap, model.NoCap, model.NoCap
	f.Foundry.Ontology.PlanAdvice = foundryconfig.CompanyResearchConfig{PerUserPerHour: model.NoCap, MonthlyUSD: noCapUSD}
	f.Foundry.Reviews.Advise.MonthlyUSD = noCapUSD
	f.Foundry.Workflows.Assess.MonthlyUSD = noCapUSD
	c := Config{
		Foundry: f.Foundry,
		Backend: BackendConfig{FoundryRead: f.Read},
		AWS:     AWSConfig{Region: "us-east-1"},
		Local: LocalConfig{SiteOrigin: "http://localhost:3000", Listen: ListenConfig{REST: ":8081", GRPC: "127.0.0.1:50061", Health: "127.0.0.1:8083"},
			MCPPort: 8081, Relay: RelayConfig{URL: helixDoor, SiteURL: helixSite},
			Team: TeamConfig{WorkspaceName: "Foundry", SessionIdle: 12 * time.Hour, SessionMax: 7 * 24 * time.Hour}},
		Log: LogConfig{Format: "json", Level: "info"},
	}
	c.Billing.Autumn.Foundry = f.Billing
	return c
}

// foundry is Foundry's configuration, as a host that runs on one machine:
// the links its Slack bot posts open on this machine's site, and so do its
// emails' (foundry.notify.site_url, unless set), where it sends mail
// (local.mail).
func (c *Config) foundry() *foundryconfig.Config {
	f := c.Foundry
	f.Slack.SiteURL = c.Local.SiteOrigin
	mails := c.Local.Mail.Enabled()
	if mails && f.Notify.SiteURL == "" {
		f.Notify.SiteURL = strings.TrimRight(c.Local.SiteOrigin, "/")
	}
	return &foundryconfig.Config{
		Foundry: f, Billing: c.Billing.Autumn.Foundry, Read: c.Backend.FoundryRead,
		Host: foundryconfig.Host{Local: true, LocalMail: mails, DetectedAI: c.detectedAI, DefaultTest: c.defaultTest},
	}
}

// load reads the configuration as a hosted deployment does: defaults, then
// the YAML file at path (if any), then HELIX_ environment variables. A
// variable names a key by its segments joined with "_" (HELIX_DB_DSN is
// db.dsn) or, for keys with underscores of their own, with "__"
// (HELIX_LOCAL__SITE_TOKEN is local.site_token); an empty one is unset.
// What an owner caps in local/.env is read by ownersCaps, and a draft or a
// turn given longer has what waits for it wait longer too. Secrets it still
// lacks come from local.secrets_dir. A foundry.ai.default with no provider is
// one found on this machine as the install starts (package ai/detect), extras
// and all; "none" is none, and no extras either.
func load(path string) (*Config, error) {
	k := koanf.New(".")
	if err := k.Load(structs.Provider(defaults(), "koanf"), nil); err != nil {
		return nil, fmt.Errorf("load defaults: %w", err)
	}
	if path != "" {
		if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
			return nil, fmt.Errorf("load %s: %w", path, err)
		}
	}
	// An empty variable is unset, as the compose file passes every one it
	// takes from local/.env: the file's value, or the default, holds.
	single := env.ProviderWithValue("HELIX_", ".", func(s, v string) (string, any) {
		if v == "" {
			return "", nil
		}
		return strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(s, "HELIX_")), "_", "."), v
	})
	nested := env.ProviderWithValue("HELIX_", ".", func(s, v string) (string, any) {
		s = strings.TrimPrefix(s, "HELIX_")
		if v == "" || !strings.Contains(s, "__") {
			return "", nil
		}
		return strings.ToLower(strings.ReplaceAll(s, "__", ".")), v
	})
	owner := koanf.New(".")
	for _, p := range []*env.Env{single, nested} {
		if err := owner.Load(p, nil); err != nil {
			return nil, fmt.Errorf("load env: %w", err)
		}
	}
	if err := k.Merge(owner); err != nil {
		return nil, fmt.Errorf("load env: %w", err)
	}
	// local.mail has no password field, so one set here would be dropped
	// unread: refused, naming where it goes.
	if k.Exists("local.mail.password") {
		return nil, errors.New("local.mail.password is never read from foundry.yaml or the environment: put the SMTP password in local.secrets_dir's smtp-password (local/.env's FOUNDRY_SMTP_PASSWORD), local.aws_secrets.smtp_password or local.azure_key_vault.smtp_password")
	}
	if err := ownersCaps(k); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	var cfg Config
	if err := k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		Tag: "koanf",
		DecoderConfig: &mapstructure.DecoderConfig{
			Result:           &cfg,
			TagName:          "koanf",
			WeaklyTypedInput: true,
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				mapstructure.StringToTimeDurationHookFunc(),
				mapstructure.StringToSliceHookFunc(","),
			),
		},
	}); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}
	f := &cfg.Foundry
	f.Ontology.Timeout = max(f.Ontology.Timeout, time.Duration(f.Ontology.Agent.Limits.MaxWallSecs)*time.Second+foundryconfig.AgentAttemptMargin)
	f.Slack.BusyWait = max(f.Slack.BusyWait, f.Agent.AttemptTimeout())
	if err := cfg.fillSecrets(); err != nil {
		return nil, err
	}
	// Refused before any secret is read from the wrong cloud.
	if err := cfg.validateClouds(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	if err := cfg.fillCloudSecrets(); err != nil {
		return nil, err
	}
	// A team install talks to no Helix: no Slack through Helix's relay.
	if cfg.Local.Team.Enabled {
		cfg.Foundry.Slack.Enabled = false
	}
	// No provider is one found on this machine; "none" is none at all.
	switch cfg.Foundry.AI.Default.Provider {
	case "":
		cfg.detectedAI = &foundryconfig.LiveAIDefault{}
	case noAI:
		cfg.Foundry.AI.Default, cfg.Foundry.AI.Extra = foundryconfig.AIDefault{}, nil
	default:
		cfg.defaultTest = &foundryconfig.LiveAIReport{}
	}
	if err := validator.New().Struct(cfg); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	return &cfg, nil
}

// ownersCaps checks what local/.env may cap, naming the variable an owner
// sets, and holds one run to its month: a month is 0, which spends nothing,
// or more, or model.NoCap; a run's cap is above 0, and never above the
// month's, so no two of them stop the install from starting.
func ownersCaps(k *koanf.Koanf) error {
	for _, run := range []struct{ key, variable string }{
		{"foundry.graph.max_job_usd", "FOUNDRY_LOAD_MAX_USD"},
		{"foundry.ontology.agent.limits.max_usd", "FOUNDRY_DRAFT_MAX_USD"},
		{"foundry.ontology.agent.limits.max_steps", "FOUNDRY_DRAFT_MAX_STEPS"},
		{"foundry.ontology.agent.limits.max_wall_secs", "FOUNDRY_DRAFT_MAX_SECS"},
		{"foundry.ask.max_usd", "FOUNDRY_ASK_MAX_USD"},
		{"foundry.ask.max_steps", "FOUNDRY_ASK_MAX_STEPS"},
		{"foundry.ask.max_reads", "FOUNDRY_ASK_MAX_READS"},
		{"foundry.agent.max_usd", "FOUNDRY_ASSISTANT_MAX_USD"},
		{"foundry.agent.max_steps", "FOUNDRY_ASSISTANT_MAX_STEPS"},
		{"foundry.agent.max_wall_secs", "FOUNDRY_ASSISTANT_MAX_SECS"},
		{"foundry.automations.max_usd", "FOUNDRY_WORKFLOWS_MAX_USD"},
	} {
		if v, err := strconv.ParseFloat(k.String(run.key), 64); err != nil || !(v > 0) || math.IsInf(v, 0) {
			return fmt.Errorf("%s (%s) is %q: it must be a number above 0, or empty for the install's own", run.variable, run.key, k.String(run.key))
		}
	}
	for _, month := range []struct{ key, variable, run string }{
		{"foundry.graph.monthly_usd", "FOUNDRY_MONTHLY_USD", "foundry.graph.max_job_usd"},
		{"foundry.ask.monthly_usd", "FOUNDRY_ASK_MONTHLY_USD", "foundry.ask.max_usd"},
		{"foundry.agent.monthly_usd", "FOUNDRY_ASSISTANT_MONTHLY_USD", "foundry.agent.max_usd"},
		{"foundry.automations.monthly_usd", "FOUNDRY_WORKFLOWS_MONTHLY_USD", "foundry.automations.max_usd"},
		// Review advice has no cap of one run.
		{"foundry.reviews.advise.monthly_usd", "FOUNDRY_REVIEW_ADVICE_MONTHLY_USD", ""},
	} {
		v, err := strconv.ParseFloat(k.String(month.key), 64)
		if err != nil || !(v >= 0) && v != float64(model.NoCap) || math.IsInf(v, 0) {
			return fmt.Errorf("%s (%s) is %q: it must be US dollars a month, 0 to spend nothing, or empty for no limit", month.variable, month.key, k.String(month.key))
		}
		if month.run == "" || v <= 0 || k.Float64(month.run) <= v {
			continue
		}
		if err := k.Set(month.run, v); err != nil {
			return err
		}
	}
	return nil
}

// validate refuses a team configuration the install can't sign anyone in
// with; a standalone install's is not read.
func (t TeamConfig) validate(secrets cloudSecrets) error {
	if !t.Enabled {
		return nil
	}
	u, err := url.Parse(t.OIDC.Issuer)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return fmt.Errorf("local.team.oidc.issuer must be the identity provider's issuer URL, got %q", t.OIDC.Issuer)
	case strings.TrimSpace(t.OIDC.ClientID) == "":
		return errors.New("local.team.oidc.client_id is required")
	case t.OIDC.ClientSecret == "" && secrets.oidcClientSecret == "":
		return fmt.Errorf("local.team.oidc.client_secret, or %s.oidc_client_secret, is required", secrets.at)
	case len(t.OwnerEmails) == 0:
		return errors.New("local.team.owner_emails names at least one owner")
	case t.SessionIdle <= 0 || t.SessionMax <= 0 || t.SessionIdle > t.SessionMax:
		return fmt.Errorf("local.team.session_idle (%s) and session_max (%s) must be positive, idle no longer than max", t.SessionIdle, t.SessionMax)
	case strings.TrimSpace(t.WorkspaceName) == "":
		return errors.New("local.team.workspace_name is required")
	}
	for _, email := range t.OwnerEmails {
		if a, err := mail.ParseAddress(strings.TrimSpace(email)); err != nil || a.Address != strings.TrimSpace(email) {
			return fmt.Errorf("local.team.owner_emails: %q is not an email address", email)
		}
	}
	for _, d := range t.AllowedDomains {
		if bare := strings.TrimPrefix(strings.TrimSpace(d), "@"); bare == "" || strings.ContainsAny(bare, " /@") || !strings.Contains(bare, ".") {
			return fmt.Errorf("local.team.allowed_domains: %q is not a domain", d)
		}
	}
	return nil
}

// validate refuses a configuration the install cannot run as: it starts
// with everything it serves, or not at all.
func (c *Config) validate() error {
	if strings.TrimSpace(c.DB.DSN) == "" {
		return errors.New("db.dsn is required")
	}
	if len(c.Local.SiteToken) < local.MinSiteToken {
		return fmt.Errorf("local.site_token must be at least %d bytes", local.MinSiteToken)
	}
	for _, endpoint := range []struct{ name, raw string }{
		{"local.site_origin", c.Local.SiteOrigin},
		{"local.helix_url", c.Local.HelixURL},
		{"local.s3.endpoint", c.Local.S3.Endpoint},
	} {
		// No endpoint is AWS S3 itself.
		if endpoint.name == "local.s3.endpoint" && endpoint.raw == "" {
			continue
		}
		u, err := url.Parse(endpoint.raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
			strings.TrimSuffix(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("%s must be an http(s) origin, got %q", endpoint.name, endpoint.raw)
		}
	}
	for _, pinned := range []struct{ name, raw, helix string }{
		{"local.relay.url", c.Local.Relay.URL, helixDoor},
		{"local.relay.site_url", c.Local.Relay.SiteURL, helixSite},
	} {
		u, err := url.Parse(pinned.raw)
		switch {
		case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "":
			return fmt.Errorf("%s must be an http(s) origin, got %q", pinned.name, pinned.raw)
		case !c.Local.Relay.AllowCustomHost && pinned.raw != pinned.helix:
			return fmt.Errorf("%s must be %s, Helix's own, unless local.relay.allow_custom_host", pinned.name, pinned.helix)
		}
	}
	if c.Local.MCPPort < 1 || c.Local.MCPPort > 65535 {
		return fmt.Errorf("local.mcp_port is a port, 1 to 65535, got %d", c.Local.MCPPort)
	}
	// A store in two clouds is said as such, before what either lacks.
	if err := c.validateClouds(); err != nil {
		return err
	}
	if (c.Local.S3.AccessKeyID == "") != (c.Local.S3.SecretAccessKey == "") {
		return errors.New("local.s3.access_key_id and local.s3.secret_access_key go together: both, or neither for the default AWS credentials")
	}
	if c.Local.S3.Endpoint != "" && c.Local.S3.AccessKeyID == "" {
		return errors.New("local.s3.access_key_id and local.s3.secret_access_key are required for the store at local.s3.endpoint")
	}
	secrets := c.cloudSecrets()
	if err := c.Local.Team.validate(secrets); err != nil {
		return err
	}
	if err := c.Local.Mail.Validate(c.Local.Team.Enabled, c.Local.mailPasswordFile != "" || secrets.smtpPassword != ""); err != nil {
		return err
	}
	if strings.TrimSpace(c.AWS.Region) == "" {
		return errors.New("aws.region is required")
	}
	for _, listen := range []struct{ name, addr string }{
		{"local.listen.rest", c.Local.Listen.REST},
		{"local.listen.grpc", c.Local.Listen.GRPC},
		{"local.listen.health", c.Local.Listen.Health},
	} {
		if strings.TrimSpace(listen.addr) == "" {
			return fmt.Errorf("%s is required", listen.name)
		}
	}
	// The install runs the API, foundry-read and every worker but people
	// enrichment's, self-healing's with foundry.heal.enabled, the
	// Assistant's with foundry.agent.enabled, automations' with
	// foundry.automations.enabled, the Slack bot's with
	// foundry.slack.enabled and the emails' with local.mail.
	f := c.foundry()
	if err := f.Validate(foundryconfig.Roles{
		API: true, Read: true, SyncWorker: true, DocumentWorker: true, OntologyWorker: true, GraphWorker: true, AskWorker: true,
		HealWorker: f.Foundry.Heal.Enabled, AgentWorker: f.Foundry.Agent.Enabled, AutomationWorker: f.Foundry.Automations.Enabled,
		SlackWorker: f.Foundry.Slack.Enabled, NotifyWorker: f.Host.SendsMail(),
	}); err != nil {
		return err
	}
	// The install's AI default, which the API reads when it starts.
	_, err := ai.NewDeployment(f)
	return err
}

// validateClouds refuses an install kept in two clouds at once, or in Azure
// without the addresses it reaches: its objects in local.s3 or
// local.azure_blob, and its secrets in local.aws_secrets or
// local.azure_key_vault, never both.
func (c *Config) validateClouds() error {
	blob, kv := c.Local.AzureBlob, c.Local.AzureKeyVault
	s3 := c.Local.S3
	if blob.URL != "" {
		if s3.Endpoint != "" || s3.AccessKeyID != "" || s3.SecretAccessKey != "" {
			return errors.New("local.azure_blob and local.s3 name two object stores: set one")
		}
		if err := azureURL("local.azure_blob.url", blob.URL, true); err != nil {
			return err
		}
		if strings.TrimSpace(c.Foundry.Sync.DataBucket) == "" {
			return errors.New("local.azure_blob needs foundry.sync.data_bucket: the container the install keeps its objects in")
		}
	}
	if !kv.names().any() && kv.URL == "" {
		return nil
	}
	if c.Local.AWSSecrets.Any() {
		return errors.New("local.azure_key_vault and local.aws_secrets name two secret stores: set one")
	}
	if kv.URL == "" {
		return errors.New("local.azure_key_vault.url is required for the secrets it names")
	}
	return azureURL("local.azure_key_vault.url", kv.URL, false)
}

// azureURL refuses raw unless it is an https origin, such as
// https://acme.vault.azure.net; with path, it may hold a path (an emulator's
// account, http://127.0.0.1:10000/devstoreaccount1, over http too).
func azureURL(name, raw string, path bool) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "":
	case u.Scheme == "https" && (path || strings.TrimSuffix(u.Path, "/") == ""):
		return nil
	case u.Scheme == "http" && path && strings.TrimSuffix(u.Path, "/") != "":
		return nil
	}
	return fmt.Errorf("%s must be an https origin, got %q", name, raw)
}
