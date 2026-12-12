package main

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/helixdb/helix-foundry/backend/local/awssecrets"
)

// teamEnvironment is what the team chart passes: no secrets directory, the
// image's store overridden with AWS S3 itself (empty values), the site
// token, a database password RDS keeps, and the team's settings, lists
// comma-separated.
func teamEnvironment(t *testing.T) {
	t.Setenv("HELIX_DB_DSN", "foundry@tcp(foundry.abc.us-east-2.rds.amazonaws.com:3306)/foundry?tls=preferred")
	t.Setenv("HELIX_LOCAL__SITE_TOKEN", siteToken)
	t.Setenv("HELIX_LOCAL__SITE_ORIGIN", "https://foundry.acme.com")
	t.Setenv("HELIX_LOCAL__S3__ENDPOINT", "")
	t.Setenv("HELIX_LOCAL__S3__ACCESS_KEY_ID", "")
	t.Setenv("HELIX_LOCAL__S3__SECRET_ACCESS_KEY", "")
	t.Setenv("HELIX_AWS_REGION", "us-east-2")
	t.Setenv("HELIX_FOUNDRY__SYNC__DATA_BUCKET", "foundry-acme-data")
	t.Setenv("HELIX_FOUNDRY__CONNECTORS__CURRENT_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("HELIX_LOCAL__AWS_SECRETS__DB", "rds!db-1234")
	t.Setenv("HELIX_LOCAL__AWS_SECRETS__OIDC_CLIENT_SECRET", "foundry/acme/oidc-client-secret")
	t.Setenv("HELIX_LOCAL__TEAM__ENABLED", "true")
	t.Setenv("HELIX_LOCAL__TEAM__WORKSPACE_NAME", "Acme")
	t.Setenv("HELIX_LOCAL__TEAM__OWNER_EMAILS", "ada@acme.com,grace@acme.com")
	t.Setenv("HELIX_LOCAL__TEAM__ALLOWED_DOMAINS", "acme.com,acme.co.uk")
	t.Setenv("HELIX_LOCAL__TEAM__OIDC__ISSUER", "https://acme.okta.com")
	t.Setenv("HELIX_LOCAL__TEAM__OIDC__CLIENT_ID", "0oa123")
}

func TestTeamConfigFromEnvironment(t *testing.T) {
	teamEnvironment(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// An empty value from the environment replaces the file's: AWS S3, with
	// the default credentials.
	if cfg.Local.S3.Endpoint != "" || cfg.Local.S3.AccessKeyID != "" || cfg.Local.S3.SecretAccessKey != "" || !cfg.Local.S3.AWS() {
		t.Fatalf("s3 = %+v", cfg.Local.S3)
	}
	team := cfg.Local.Team
	if !team.Enabled || team.WorkspaceName != "Acme" || team.OIDC.Issuer != "https://acme.okta.com" || team.OIDC.ClientID != "0oa123" {
		t.Fatalf("team = %+v", team)
	}
	if !slices.Equal(team.OwnerEmails, []string{"ada@acme.com", "grace@acme.com"}) || !slices.Equal(team.AllowedDomains, []string{"acme.com", "acme.co.uk"}) {
		t.Fatalf("owners %q, domains %q", team.OwnerEmails, team.AllowedDomains)
	}
	if team.SessionIdle != 12*time.Hour || team.SessionMax != 7*24*time.Hour {
		t.Fatalf("sessions %s / %s", team.SessionIdle, team.SessionMax)
	}
	if a := cfg.Local.AWSSecrets; a.DB != "rds!db-1234" || a.OIDCClientSecret != "foundry/acme/oidc-client-secret" || a.ConnectorKey != "" {
		t.Fatalf("aws secrets = %+v", a)
	}
	// The DSN keeps no password: each connection reads RDS's.
	if cfg.DB.DSN != "foundry@tcp(foundry.abc.us-east-2.rds.amazonaws.com:3306)/foundry?tls=preferred" {
		t.Fatalf("dsn = %q", cfg.DB.DSN)
	}
	// A team install talks to no Helix.
	if cfg.foundry().Foundry.Slack.Enabled {
		t.Fatal("Slack through Helix's relay is on")
	}
	policy := cfg.teamPolicy()
	if !policy.IsOwner("Grace@acme.com") || !policy.Allows("bob@acme.co.uk") || policy.Allows("eve@evil.com") {
		t.Fatalf("policy = %+v", policy)
	}
}

func TestTeamValidate(t *testing.T) {
	teamEnvironment(t)
	valid := func() *Config {
		c, err := load("foundry.yaml")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"no issuer":          {func(c *Config) { c.Local.Team.OIDC.Issuer = "" }, "local.team.oidc.issuer"},
		"an issuer's query":  {func(c *Config) { c.Local.Team.OIDC.Issuer = "https://idp?x=1" }, "local.team.oidc.issuer"},
		"no client id":       {func(c *Config) { c.Local.Team.OIDC.ClientID = " " }, "local.team.oidc.client_id"},
		"no client secret":   {func(c *Config) { c.Local.AWSSecrets.OIDCClientSecret = "" }, "client_secret"},
		"no owner":           {func(c *Config) { c.Local.Team.OwnerEmails = nil }, "owner_emails names at least one owner"},
		"an owner no email":  {func(c *Config) { c.Local.Team.OwnerEmails = []string{"ada"} }, "is not an email address"},
		"a domain with @":    {func(c *Config) { c.Local.Team.AllowedDomains = []string{"ada@acme.com"} }, "is not a domain"},
		"idle past max":      {func(c *Config) { c.Local.Team.SessionIdle = 8 * 24 * time.Hour }, "session_idle"},
		"no workspace name":  {func(c *Config) { c.Local.Team.WorkspaceName = " " }, "workspace_name"},
		"one store key only": {func(c *Config) { c.Local.S3.AccessKeyID = "AKIA" }, "go together"},
		"a store with no key": {func(c *Config) {
			c.Local.S3.Endpoint = "http://storage:8333"
		}, "required for the store at local.s3.endpoint"},
	} {
		t.Run(name, func(t *testing.T) {
			c := valid()
			tc.change(c)
			if err := c.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// A configured client secret needs no Secrets Manager.
	c := valid()
	c.Local.AWSSecrets.OIDCClientSecret, c.Local.Team.OIDC.ClientSecret = "", "s3cret"
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	if s, err := c.oidcClientSecret()(context.Background()); err != nil || s != "s3cret" {
		t.Fatalf("client secret = %q, %v", s, err)
	}
	// An allowed domain may be written with its @.
	c.Local.Team.AllowedDomains = []string{"@acme.com"}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}

// fakeSecretsManager is Secrets Manager in memory.
type fakeSecretsManager struct{ values map[string]string }

func (f *fakeSecretsManager) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	v, ok := f.values[aws.ToString(in.SecretId)]
	if !ok {
		return nil, &types.ResourceNotFoundException{Message: aws.String("no value")}
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(v)}, nil
}

func (f *fakeSecretsManager) PutSecretValue(_ context.Context, in *secretsmanager.PutSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	f.values[aws.ToString(in.SecretId)] = aws.ToString(in.SecretString)
	return &secretsmanager.PutSecretValueOutput{}, nil
}

// The connector key is made once and kept in Secrets Manager; every later
// start reads it. The client secret is read when asked for, "" until there.
func TestSecretsFromSecretsManager(t *testing.T) {
	fake := &fakeSecretsManager{values: map[string]string{}}
	regions := []string{}
	prior := newAWSSecrets
	newAWSSecrets = func(_ context.Context, region string) (awssecrets.Secrets, error) {
		regions = append(regions, region)
		return awssecrets.Secrets{API: fake}, nil
	}
	t.Cleanup(func() { newAWSSecrets = prior })

	teamEnvironment(t)
	t.Setenv("HELIX_FOUNDRY__CONNECTORS__CURRENT_KEY", "")
	t.Setenv("HELIX_LOCAL__AWS_SECRETS__CONNECTOR_KEY", "foundry/acme/connector-key")
	first, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	key := first.Foundry.Connectors.CurrentKey
	if raw, err := base64.StdEncoding.DecodeString(key); err != nil || len(raw) != 32 || fake.values["foundry/acme/connector-key"] != key {
		t.Fatalf("key = %q (%v); stored %q", key, err, fake.values["foundry/acme/connector-key"])
	}
	again, err := load("foundry.yaml")
	if err != nil || again.Foundry.Connectors.CurrentKey != key {
		t.Fatalf("a second start made another key: %v", err)
	}
	if len(regions) == 0 || regions[0] != "us-east-2" {
		t.Fatalf("regions = %v", regions)
	}

	read := again.oidcClientSecret()
	if s, err := read(context.Background()); err != nil || s != "" {
		t.Fatalf("before = %q, %v", s, err)
	}
	fake.values["foundry/acme/oidc-client-secret"] = "from-the-customer"
	if s, err := read(context.Background()); err != nil || s != "from-the-customer" {
		t.Fatalf("after = %q, %v", s, err)
	}
}
