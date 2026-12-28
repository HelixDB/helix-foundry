package main

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"

	"github.com/helixdb/helix-foundry/backend/host/local/keyvault"
)

// azureEnvironment is what the team chart passes on Azure: no secrets
// directory and no S3, the blob account and the vault, the database's
// credentials in the vault (Azure Database for MySQL over verified TLS),
// and the team's settings.
func azureEnvironment(t *testing.T) {
	t.Setenv("HELIX_DB_DSN", "foundry@tcp(mysql-acme.mysql.database.azure.com:3306)/foundry?tls=true")
	t.Setenv("HELIX_LOCAL__SITE_TOKEN", siteToken)
	t.Setenv("HELIX_LOCAL__SITE_ORIGIN", "https://foundry.acme.com")
	t.Setenv("HELIX_FOUNDRY__SYNC__DATA_BUCKET", "foundry-data")
	t.Setenv("HELIX_LOCAL__AZURE_BLOB__URL", "https://stacme.blob.core.windows.net")
	t.Setenv("HELIX_LOCAL__AZURE_KEY_VAULT__URL", "https://kv-acme.vault.azure.net")
	t.Setenv("HELIX_LOCAL__AZURE_KEY_VAULT__CONNECTOR_KEY", "connector-key")
	t.Setenv("HELIX_LOCAL__AZURE_KEY_VAULT__OIDC_CLIENT_SECRET", "oidc-client-secret")
	t.Setenv("HELIX_LOCAL__AZURE_KEY_VAULT__DB", "mysql")
	t.Setenv("HELIX_LOCAL__TEAM__ENABLED", "true")
	t.Setenv("HELIX_LOCAL__TEAM__WORKSPACE_NAME", "Acme")
	t.Setenv("HELIX_LOCAL__TEAM__OWNER_EMAILS", "ada@acme.com")
	t.Setenv("HELIX_LOCAL__TEAM__OIDC__ISSUER", "https://login.microsoftonline.com/d6947c02-0000-0000-0000-000000000000/v2.0")
	t.Setenv("HELIX_LOCAL__TEAM__OIDC__CLIENT_ID", "4f2c")
}

// fakeVault is Key Vault in memory, one version a secret.
type fakeVault struct {
	values map[string]string
	sets   int
}

func (f *fakeVault) Get(_ context.Context, name, _ string) (string, error) {
	v, ok := f.values[name]
	if !ok {
		return "", &azcore.ResponseError{ErrorCode: "SecretNotFound", StatusCode: http.StatusNotFound}
	}
	return v, nil
}

func (f *fakeVault) Set(_ context.Context, name, value string) error {
	f.sets++
	f.values[name] = value
	return nil
}

func (f *fakeVault) Versions(_ context.Context, name string) ([]keyvault.Version, error) {
	if _, ok := f.values[name]; !ok {
		return nil, nil
	}
	return []keyvault.Version{{ID: "1", Enabled: true}}, nil
}

func useFakeVault(t *testing.T) (*fakeVault, *[]string) {
	fake := &fakeVault{values: map[string]string{}}
	var vaults []string
	prior := newKeyVault
	newKeyVault = func(vaultURL string) (keyvault.Secrets, error) {
		vaults = append(vaults, vaultURL)
		return keyvault.Secrets{API: fake}, nil
	}
	t.Cleanup(func() { newKeyVault = prior })
	return fake, &vaults
}

// On Azure the connector key is made once and kept in Key Vault; every later
// start reads it. The client secret and the database's credentials are read
// there too, and no AWS secret is read.
func TestAzureConfigFromEnvironment(t *testing.T) {
	fake, vaults := useFakeVault(t)
	priorAWS := newAWSSecrets
	t.Cleanup(func() { newAWSSecrets = priorAWS })
	newAWSSecrets = nil // a call panics: no AWS secret is read

	azureEnvironment(t)
	first, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	key := first.Foundry.Connectors.CurrentKey
	if raw, err := base64.StdEncoding.DecodeString(key); err != nil || len(raw) != 32 || fake.values["connector-key"] != key {
		t.Fatalf("key = %q (%v); stored %q", key, err, fake.values["connector-key"])
	}
	again, err := load("foundry.yaml")
	if err != nil || again.Foundry.Connectors.CurrentKey != key || fake.sets != 1 {
		t.Fatalf("a second start made another key (%d stores): %v", fake.sets, err)
	}
	if len(*vaults) == 0 || (*vaults)[0] != "https://kv-acme.vault.azure.net" {
		t.Fatalf("vaults = %v", *vaults)
	}
	if cfg := again.Local; cfg.AzureBlob.URL != "https://stacme.blob.core.windows.net" || !cfg.S3.AWS() || cfg.S3.AccessKeyID != "" {
		t.Fatalf("stores: blob %+v, s3 %+v", cfg.AzureBlob, cfg.S3)
	}
	cloud := again.cloudSecrets()
	if cloud.at != "local.azure_key_vault" || cloud.db != "mysql" || cloud.oidcClientSecret != "oidc-client-secret" {
		t.Fatalf("cloud secrets = %+v", cloud)
	}

	read := again.oidcClientSecret()
	if s, err := read(context.Background()); err != nil || s != "" {
		t.Fatalf("before = %q, %v", s, err)
	}
	fake.values["oidc-client-secret"] = "from-the-customer"
	if s, err := read(context.Background()); err != nil || s != "from-the-customer" {
		t.Fatalf("after = %q, %v", s, err)
	}
	store, err := cloud.open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fake.values["mysql"] = `{"username":"foundry","password":"from-terraform"}`
	if v, err := store.Get(context.Background(), cloud.db); err != nil || !strings.Contains(v, "from-terraform") {
		t.Fatalf("db secret = %q, %v", v, err)
	}
}

// The mail's password comes from the vault too: read once as the install
// starts, refused while it has no value, then at every send.
func TestAzureMailPassword(t *testing.T) {
	fake, _ := useFakeVault(t)
	azureEnvironment(t)
	t.Setenv("HELIX_LOCAL__MAIL__HOST", "smtp.acme.com")
	t.Setenv("HELIX_LOCAL__MAIL__USERNAME", "foundry")
	t.Setenv("HELIX_LOCAL__MAIL__FROM", "Foundry <foundry@acme.com>")
	t.Setenv("HELIX_LOCAL__AZURE_KEY_VAULT__SMTP_PASSWORD", "smtp-password")
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mailPassword(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "local.azure_key_vault.smtp_password has no value yet") {
		t.Fatalf("err = %v", err)
	}
	fake.values["smtp-password"] = "hunter2"
	read, err := mailPassword(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := read(context.Background()); err != nil || p != "hunter2" {
		t.Fatalf("password %q, %v", p, err)
	}
}

func TestAzureValidate(t *testing.T) {
	useFakeVault(t)
	azureEnvironment(t)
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
		"two object stores":       {func(c *Config) { c.Local.S3.Endpoint = "http://storage:8333" }, "local.azure_blob and local.s3"},
		"S3 keys beside blob":     {func(c *Config) { c.Local.S3.AccessKeyID, c.Local.S3.SecretAccessKey = "AKIA", "x" }, "local.azure_blob and local.s3"},
		"a blob URL with a key":   {func(c *Config) { c.Local.AzureBlob.URL = "https://stacme.blob.core.windows.net/?sv=1" }, "local.azure_blob.url"},
		"a blob URL over http":    {func(c *Config) { c.Local.AzureBlob.URL = "http://stacme.blob.core.windows.net" }, "local.azure_blob.url"},
		"no container":            {func(c *Config) { c.Foundry.Sync.DataBucket = " " }, "foundry.sync.data_bucket"},
		"two secret stores":       {func(c *Config) { c.Local.AWSSecrets.DB = "rds!db-1234" }, "local.azure_key_vault and local.aws_secrets"},
		"secrets with no vault":   {func(c *Config) { c.Local.AzureKeyVault.URL = "" }, "local.azure_key_vault.url is required"},
		"a vault with a path":     {func(c *Config) { c.Local.AzureKeyVault.URL = "https://kv-acme.vault.azure.net/secrets" }, "local.azure_key_vault.url"},
		"no client secret":        {func(c *Config) { c.Local.AzureKeyVault.OIDCClientSecret = "" }, "local.azure_key_vault.oidc_client_secret"},
		"a vault over plain http": {func(c *Config) { c.Local.AzureKeyVault.URL = "http://kv-acme.vault.azure.net" }, "local.azure_key_vault.url"},
	} {
		t.Run(name, func(t *testing.T) {
			c := valid()
			tc.change(c)
			if err := c.validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// An emulator's account is addressed by path, and may be plain http.
	c := valid()
	c.Local.AzureBlob.URL = "http://127.0.0.1:10000/devstoreaccount1"
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	// Mixing clouds is refused as foundry starts, before any secret is read.
	t.Setenv("HELIX_LOCAL__AWS_SECRETS__CONNECTOR_KEY", "foundry/acme/connector-key")
	if _, err := load("foundry.yaml"); err == nil || !strings.Contains(err.Error(), "two secret stores") {
		t.Fatalf("err = %v", err)
	}
}

// Without local.azure_blob the install keeps no Azure store.
func TestNoAzureObjects(t *testing.T) {
	teamEnvironment(t)
	cfg, err := load("foundry.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if objects, err := newObjects(cfg); err != nil || objects != nil {
		t.Fatalf("objects = %v, %v", objects, err)
	}
	if got := cfg.cloudSecrets().at; got != "local.aws_secrets" {
		t.Fatalf("secrets at %s", got)
	}
}
