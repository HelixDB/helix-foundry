package main

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/config"
	gomysql "github.com/go-sql-driver/mysql"

	"github.com/helixdb/helix-foundry/backend/host/local/awssecrets"
	"github.com/helixdb/helix-foundry/backend/host/local/keyvault"
)

// cloudSecretsTimeout bounds reading the install's secrets as it starts.
const cloudSecretsTimeout = 30 * time.Second

// dbCredentialsTTL is how long the database's credentials are used before
// they are read again; a refused password reads them again at once.
const dbCredentialsTTL = 5 * time.Minute

// secretStore keeps a team install's secrets in its cloud: AWS Secrets
// Manager (awssecrets.Secrets) or Azure Key Vault (keyvault.Secrets).
type secretStore interface {
	// Get is the secret's value, "" while it has none.
	Get(ctx context.Context, id string) (string, error)
	// GetOrMake is the secret's value, or one generate makes, stored once.
	GetOrMake(ctx context.Context, id string, generate func() (string, error)) (string, error)
}

// newAWSSecrets is Secrets Manager in region, with the default AWS
// credentials (EKS Pod Identity in a customer's cluster). Tests replace it.
var newAWSSecrets = func(ctx context.Context, region string) (awssecrets.Secrets, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return awssecrets.Secrets{}, fmt.Errorf("load AWS credentials: %w", err)
	}
	return awssecrets.New(cfg), nil
}

// newKeyVault is the Key Vault at vaultURL, reached as azureCredential's
// identity. Tests replace it.
var newKeyVault = func(vaultURL string) (keyvault.Secrets, error) {
	cred, err := azureCredential()
	if err != nil {
		return keyvault.Secrets{}, err
	}
	return keyvault.New(vaultURL, cred)
}

// azureCredential is the identity the install reaches Azure as: in a
// customer's AKS cluster, the pod's workload identity, whose client ID,
// tenant and token file the workload identity webhook puts in the
// environment. One for the process, so its tokens are cached.
var azureCredential = sync.OnceValues(func() (azcore.TokenCredential, error) {
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, fmt.Errorf("load Azure credentials: %w", err)
	}
	return cred, nil
})

// cloudSecrets are the install's secrets kept in its cloud, by name, and
// where: local.azure_key_vault's when it names a vault or a secret, else
// local.aws_secrets's (none named: the install keeps none there).
type cloudSecrets struct {
	// at is the key they are configured under, for messages.
	at                                               string
	connectorKey, oidcClientSecret, db, smtpPassword string
	open                                             func(ctx context.Context) (secretStore, error)
}

// any reports whether s names any secret.
func (s cloudSecrets) any() bool {
	return s.connectorKey != "" || s.oidcClientSecret != "" || s.db != "" || s.smtpPassword != ""
}

func (c *Config) cloudSecrets() cloudSecrets {
	if kv := c.Local.AzureKeyVault; kv.URL != "" || kv.names().any() {
		s := kv.names()
		s.open = func(context.Context) (secretStore, error) { return newKeyVault(kv.URL) }
		return s
	}
	a := c.Local.AWSSecrets
	return cloudSecrets{
		at: "local.aws_secrets", connectorKey: a.ConnectorKey, oidcClientSecret: a.OIDCClientSecret, db: a.DB, smtpPassword: a.SMTPPassword,
		open: func(ctx context.Context) (secretStore, error) { return newAWSSecrets(ctx, c.AWS.Region) },
	}
}

// fillCloudSecrets reads the secrets the install keeps in its cloud that it
// needs as it starts: the connector key, made and stored there once while
// there is none. The identity provider's client secret is read when someone
// signs in, and the database's password at each new connection.
func (c *Config) fillCloudSecrets() error {
	s := c.cloudSecrets()
	if s.connectorKey == "" || c.Foundry.Connectors.CurrentKey != "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), cloudSecretsTimeout)
	defer cancel()
	store, err := s.open(ctx)
	if err != nil {
		return err
	}
	key, err := store.GetOrMake(ctx, s.connectorKey, randomKey)
	if err != nil {
		return fmt.Errorf("%s.connector_key: %w", s.at, err)
	}
	c.Foundry.Connectors.CurrentKey = key
	return nil
}

// oidcClientSecret reads the identity provider's client secret: the one
// configured, else the cloud's oidc_client_secret ("" while that has no
// value yet).
func (c *Config) oidcClientSecret() func(ctx context.Context) (string, error) {
	s := c.cloudSecrets()
	if secret := c.Local.Team.OIDC.ClientSecret; secret != "" || s.oidcClientSecret == "" {
		return func(context.Context) (string, error) { return secret, nil }
	}
	return func(ctx context.Context) (string, error) {
		store, err := s.open(ctx)
		if err != nil {
			return "", err
		}
		return store.Get(ctx, s.oidcClientSecret)
	}
}

// rotatingConnector connects to MySQL with the credentials kept in a secret
// (RDS's managed master user's, or those the install's Terraform wrote to
// Key Vault), read for each new connection (cached for dbCredentialsTTL) and
// read again at once when the server refuses them, since they rotate.
type rotatingConnector struct {
	cfg   *gomysql.Config
	creds *awssecrets.DBCredentials
}

func (c rotatingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	for attempt := 0; ; attempt++ {
		user, password, err := c.creds.Get(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		cfg := c.cfg.Clone()
		if user != "" {
			cfg.User = user
		}
		cfg.Passwd = password
		connector, err := gomysql.NewConnector(cfg)
		if err != nil {
			return nil, err
		}
		conn, err := connector.Connect(ctx)
		var refused *gomysql.MySQLError
		if attempt == 0 && errors.As(err, &refused) && refused.Number == 1045 {
			continue
		}
		return conn, err
	}
}

func (c rotatingConnector) Driver() driver.Driver { return &gomysql.MySQLDriver{} }
