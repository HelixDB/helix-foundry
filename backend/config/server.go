package config

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"regexp"
)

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
