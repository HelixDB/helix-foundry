// Package keyvault reads a team install's secrets from Azure Key Vault in the
// customer's own subscription (local.azure_key_vault), as package awssecrets
// reads them from AWS Secrets Manager: the connector key, made once and
// stored there if the vault has no such secret yet; the identity provider's
// client secret, which the customer puts there; the database's credentials,
// which the install's Terraform writes there; and the SMTP server's password.
// It signs in as the pod's AKS workload identity (azidentity's default
// credential), which needs Key Vault Secrets User on the vault, and Key Vault
// Secrets Officer on the connector key's secret to store it the first time.
package keyvault

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
)

// Version is one version of a secret, as Key Vault lists them.
type Version struct {
	ID      string
	Created time.Time
	Enabled bool
}

// API is what the package calls of Key Vault; client is it.
type API interface {
	// Get is the value of version of the secret name, its current one for
	// "": Key Vault's 404 when the vault has no such secret.
	Get(ctx context.Context, name, version string) (string, error)
	// Set stores value as the secret's new current version.
	Set(ctx context.Context, name, value string) error
	// Versions lists every version of the secret.
	Versions(ctx context.Context, name string) ([]Version, error)
}

// New is the vault at vaultURL (https://<vault>.vault.azure.net), reached as
// cred.
func New(vaultURL string, cred azcore.TokenCredential) (Secrets, error) {
	c, err := azsecrets.NewClient(vaultURL, cred, nil)
	if err != nil {
		return Secrets{}, fmt.Errorf("key vault %s: %w", vaultURL, err)
	}
	return Secrets{API: client{c}}, nil
}

// Secrets reads and writes secrets by name.
type Secrets struct{ API API }

// Get is the secret's current value, trimmed; "" while the vault has no such
// secret.
func (s Secrets) Get(ctx context.Context, name string) (string, error) {
	v, err := s.API.Get(ctx, name, "")
	if notFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read secret %s: %w", name, err)
	}
	return strings.TrimSpace(v), nil
}

// GetOrMake is the secret's value, or, while it has none, one generate makes,
// stored once: whichever start stores first, every start reads the same.
// Key Vault has no store-if-absent: a start that stores keeps the oldest
// enabled version holding a value (by its creation, then its id), and makes
// it current again when another start stored after it, so every start, and
// every later one reading the current version, agrees on it.
func (s Secrets) GetOrMake(ctx context.Context, name string, generate func() (string, error)) (string, error) {
	v, err := s.Get(ctx, name)
	if err != nil || v != "" {
		return v, err
	}
	made, err := generate()
	if err != nil {
		return "", err
	}
	if err := s.API.Set(ctx, name, made); err != nil {
		return "", fmt.Errorf("store secret %s: %w", name, err)
	}
	first, err := s.first(ctx, name)
	if err != nil {
		return "", err
	}
	current, err := s.Get(ctx, name)
	if err != nil {
		return "", err
	}
	if current != first {
		if err := s.API.Set(ctx, name, first); err != nil {
			return "", fmt.Errorf("store secret %s: %w", name, err)
		}
	}
	return first, nil
}

// first is the value of the secret's oldest enabled version that holds one.
func (s Secrets) first(ctx context.Context, name string) (string, error) {
	versions, err := s.API.Versions(ctx, name)
	if err != nil {
		return "", fmt.Errorf("list secret %s: %w", name, err)
	}
	slices.SortFunc(versions, func(a, b Version) int {
		return cmp.Or(a.Created.Compare(b.Created), strings.Compare(a.ID, b.ID))
	})
	for _, version := range versions {
		if !version.Enabled {
			continue
		}
		v, err := s.API.Get(ctx, name, version.ID)
		if err != nil {
			return "", fmt.Errorf("read secret %s version %s: %w", name, version.ID, err)
		}
		if v = strings.TrimSpace(v); v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("secret %s has no value after it was stored", name)
}

// notFound is Key Vault's answer for a secret the vault doesn't hold.
func notFound(err error) bool {
	var re *azcore.ResponseError
	return errors.As(err, &re) && re.StatusCode == http.StatusNotFound
}

// client is API on Azure's SDK.
type client struct{ c *azsecrets.Client }

func (c client) Get(ctx context.Context, name, version string) (string, error) {
	resp, err := c.c.GetSecret(ctx, name, version, nil)
	if err != nil {
		return "", err
	}
	if resp.Value == nil {
		return "", nil
	}
	return *resp.Value, nil
}

func (c client) Set(ctx context.Context, name, value string) error {
	_, err := c.c.SetSecret(ctx, name, azsecrets.SetSecretParameters{Value: &value}, nil)
	return err
}

func (c client) Versions(ctx context.Context, name string) ([]Version, error) {
	var versions []Version
	pages := c.c.NewListSecretPropertiesVersionsPager(name, nil)
	for pages.More() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range page.Value {
			if p == nil || p.ID == nil {
				continue
			}
			v := Version{ID: p.ID.Version(), Enabled: true}
			if a := p.Attributes; a != nil {
				if a.Created != nil {
					v.Created = *a.Created
				}
				if a.Enabled != nil {
					v.Enabled = *a.Enabled
				}
			}
			versions = append(versions, v)
		}
	}
	return versions, nil
}
