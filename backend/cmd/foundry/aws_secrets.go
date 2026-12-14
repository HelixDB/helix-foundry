package main

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	gomysql "github.com/go-sql-driver/mysql"

	"github.com/helixdb/helix-foundry/backend/local/awssecrets"
)

// awsSecretsTimeout bounds reading the install's secrets as it starts.
const awsSecretsTimeout = 30 * time.Second

// dbCredentialsTTL is how long the database's credentials are used before
// they are read again; a refused password reads them again at once.
const dbCredentialsTTL = 5 * time.Minute

// newAWSSecrets is Secrets Manager in region, with the default AWS
// credentials (EKS Pod Identity in a customer's cluster). Tests replace it.
var newAWSSecrets = func(ctx context.Context, region string) (awssecrets.Secrets, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return awssecrets.Secrets{}, fmt.Errorf("load AWS credentials: %w", err)
	}
	return awssecrets.New(cfg), nil
}

// fillAWSSecrets reads the secrets local.aws_secrets names that the install
// needs as it starts: the connector key, made and stored there once while
// the secret has none. The identity provider's client secret is read when
// someone signs in, and the database's password at each new connection.
func (c *Config) fillAWSSecrets() error {
	id := c.Local.AWSSecrets.ConnectorKey
	if id == "" || c.Foundry.Connectors.CurrentKey != "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), awsSecretsTimeout)
	defer cancel()
	secrets, err := newAWSSecrets(ctx, c.AWS.Region)
	if err != nil {
		return err
	}
	key, err := secrets.GetOrMake(ctx, id, randomKey)
	if err != nil {
		return fmt.Errorf("local.aws_secrets.connector_key: %w", err)
	}
	c.Foundry.Connectors.CurrentKey = key
	return nil
}

// oidcClientSecret reads the identity provider's client secret: the one
// configured, else local.aws_secrets.oidc_client_secret's ("" while that
// has no value yet).
func (c *Config) oidcClientSecret() func(ctx context.Context) (string, error) {
	if s := c.Local.Team.OIDC.ClientSecret; s != "" || c.Local.AWSSecrets.OIDCClientSecret == "" {
		return func(context.Context) (string, error) { return s, nil }
	}
	return func(ctx context.Context) (string, error) {
		secrets, err := newAWSSecrets(ctx, c.AWS.Region)
		if err != nil {
			return "", err
		}
		return secrets.Get(ctx, c.Local.AWSSecrets.OIDCClientSecret)
	}
}

// rotatingConnector connects to MySQL with the credentials RDS keeps in a
// secret, read for each new connection (cached for dbCredentialsTTL) and
// read again at once when the server refuses them, since RDS rotates them.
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
