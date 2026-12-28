// Package awssecrets reads a team install's secrets from AWS Secrets Manager
// in the customer's own account (local.aws_secrets): the connector key, made
// once and stored there if the secret has no value yet; the identity
// provider's client secret, which the customer puts there; and the database's
// credentials, as RDS keeps them for a master user it manages.
package awssecrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
)

// API is what the package calls of Secrets Manager;
// *secretsmanager.Client is it.
type API interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
	PutSecretValue(ctx context.Context, in *secretsmanager.PutSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error)
}

var _ API = (*secretsmanager.Client)(nil)

// New is the Secrets Manager of cfg's region and credentials.
func New(cfg aws.Config) Secrets { return Secrets{API: secretsmanager.NewFromConfig(cfg)} }

// Secrets reads and writes secrets by id (a name or an ARN).
type Secrets struct{ API API }

// Get is the secret's current value, trimmed; "" while it has none (a
// secret made without a value has no AWSCURRENT version).
func (s Secrets) Get(ctx context.Context, id string) (string, error) {
	out, err := s.API.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(id)})
	var missing *types.ResourceNotFoundException
	if errors.As(err, &missing) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read secret %s: %w", id, err)
	}
	return strings.TrimSpace(aws.ToString(out.SecretString)), nil
}

// firstValue is the client request token of the first value GetOrMake
// stores: a second store of the same token with another value is refused,
// so two starts that race store one value between them.
const firstValue = "foundry-first-value-00000000000000000000"

// GetOrMake is the secret's value, or, while it has none, one generate makes,
// stored once: whichever start stores first, every start reads the same.
func (s Secrets) GetOrMake(ctx context.Context, id string, generate func() (string, error)) (string, error) {
	v, err := s.Get(ctx, id)
	if err != nil || v != "" {
		return v, err
	}
	made, err := generate()
	if err != nil {
		return "", err
	}
	_, putErr := s.API.PutSecretValue(ctx, &secretsmanager.PutSecretValueInput{
		SecretId: aws.String(id), SecretString: aws.String(made), ClientRequestToken: aws.String(firstValue),
	})
	var exists *types.ResourceExistsException
	if putErr != nil && !errors.As(putErr, &exists) {
		return "", fmt.Errorf("store secret %s: %w", id, putErr)
	}
	// Read back what is stored: another start's value, if it stored first.
	v, err = s.Get(ctx, id)
	if err == nil && v == "" {
		err = fmt.Errorf("secret %s has no value after it was stored", id)
	}
	return v, err
}

// Reader reads a secret's value by id, "" while it has none: Secrets reads
// Secrets Manager's, and keyvault.Secrets reads Azure Key Vault's.
type Reader interface {
	Get(ctx context.Context, id string) (string, error)
}

// DBCredentials are a database's user and password, as RDS keeps a managed
// master user's ({"username", "password"}), or an install's Terraform writes
// them to Key Vault in the same shape, read at most every TTL, or at once
// when asked to (the password was refused: it may have been rotated).
type DBCredentials struct {
	Secrets Reader
	ID      string
	TTL     time.Duration
	Now     func() time.Time

	mu       sync.Mutex
	user     string
	password string
	read     time.Time
}

// Get is the credentials; fresh reads them again whatever their age.
func (d *DBCredentials) Get(ctx context.Context, fresh bool) (user, password string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	if !fresh && d.password != "" && now().Sub(d.read) < d.TTL {
		return d.user, d.password, nil
	}
	raw, err := d.Secrets.Get(ctx, d.ID)
	if err != nil {
		return "", "", err
	}
	var v struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if raw == "" || json.Unmarshal([]byte(raw), &v) != nil || v.Password == "" {
		return "", "", fmt.Errorf("secret %s holds no database password ({\"username\", \"password\"})", d.ID)
	}
	d.user, d.password, d.read = v.Username, v.Password, now()
	return d.user, d.password, nil
}
