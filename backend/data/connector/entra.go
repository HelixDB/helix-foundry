package connector

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// Kinds that read a Microsoft service as the customer's own Entra app
// registration (microsoft365, powerbi) sign in here: an app-only token from
// the client-credentials grant, with the client secret as the credential.

var (
	// entraTenantRE is a directory (tenant) ID or one of its domains.
	entraTenantRE = regexp.MustCompile(`^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+)$`)
	// entraGUIDRE is an application (client) ID, or any other Entra or
	// Power BI object ID.
	entraGUIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// entraTokenMargin is how much of a token's life must be left for a request
// to use it: Entra's app tokens live 60 to 90 minutes.
const entraTokenMargin = 5 * time.Minute

// entraSecretShape is the client secret's shape, checked without the
// network: a value of printable ASCII the length Entra makes them.
func entraSecretShape(secret string) error {
	secret = strings.TrimSpace(secret)
	if len(secret) < 16 || len(secret) > 256 || strings.ContainsFunc(secret, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return invalid("paste the client secret's value (not its ID) from the app registration's Certificates & secrets")
	}
	return nil
}

// entraSecretHint is a client secret's first three characters, as the Entra
// admin center shows a secret's value.
func entraSecretHint(secret string) string {
	secret = strings.TrimSpace(secret)
	if len(secret) < 16 {
		return "…"
	}
	return secret[:3] + "…"
}

// entraApp is one read's sign-in as the app: it takes a token when first
// asked and again near its expiry or when the service refuses it.
type entraApp struct {
	// provider is the kind's display name, for the AuthError of a secret
	// Entra rejects.
	provider       string
	tenant, client string
	http           *http.Client
	exchange       *clientcredentials.Config

	mu    sync.Mutex
	token *oauth2.Token
}

// newEntraApp signs in to tenant at login (https://login.microsoftonline.com)
// as client with secret, for scope (a resource's /.default).
func newEntraApp(provider, login string, client *http.Client, tenant, clientID, secret, scope string) *entraApp {
	return &entraApp{provider: provider, tenant: tenant, client: clientID, http: client, exchange: &clientcredentials.Config{
		ClientID: clientID, ClientSecret: strings.TrimSpace(secret), Scopes: []string{scope},
		TokenURL: login + "/" + m365Escape(tenant) + "/oauth2/v2.0/token", AuthStyle: oauth2.AuthStyleInParams,
	}}
}

// tokenFor is the app's access token, a new one in place of rejected, the
// token the service refused, if that is the one held. The exchange is
// retried on no answer, a 429 or a 5xx.
func (a *entraApp) tokenFor(ctx context.Context, rejected string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != nil && a.token.AccessToken != rejected && (a.token.Expiry.IsZero() || time.Until(a.token.Expiry) > entraTokenMargin) {
		return a.token.AccessToken, nil
	}
	exchange := context.WithValue(ctx, oauth2.HTTPClient, a.http)
	for attempt := 0; ; attempt++ {
		token, err := a.exchange.Token(exchange)
		if err == nil {
			a.token = token
			return token.AccessToken, nil
		}
		var answer *oauth2.RetrieveError
		answered := errors.As(err, &answer)
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case answered && answer.Response.StatusCode != http.StatusTooManyRequests && answer.Response.StatusCode < 500:
			return "", a.refusal(answer)
		}
		retryAfter := ""
		if answered {
			retryAfter = answer.Response.Header.Get("Retry-After")
		}
		if attempt == maxRetries || longWait(ctx, retryAfter) {
			return "", refused(err, "could not reach Microsoft's sign-in service; try again")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(retryBackoff(attempt, retryAfter)):
		}
	}
}

// refusal says why Entra refused the app a token, by the AADSTS code its
// error_description starts with. A wrong or expired client secret is the
// credential rejected; a tenant or app Entra doesn't know is the settings'.
func (a *entraApp) refusal(answer *oauth2.RetrieveError) error {
	code, _, _ := strings.Cut(answer.ErrorDescription, ":")
	switch code {
	case "AADSTS90002", "AADSTS900023", "AADSTS90023":
		return refused(nil, "Microsoft has no tenant %s; check the directory (tenant) ID", a.tenant)
	case "AADSTS700016":
		return refused(nil, "tenant %s has no app with client ID %s; check the application (client) ID", a.tenant, a.client)
	case "AADSTS7000222":
		return rejectedCredential(a.provider, nil, "this client secret has expired; add a new one to the app registration and paste its value")
	case "AADSTS7000215", "AADSTS7000216":
		return rejectedCredential(a.provider, nil, "Microsoft rejected this client secret; paste the secret's value, not its ID")
	}
	if answer.ErrorCode == "invalid_client" {
		return rejectedCredential(a.provider, nil, "Microsoft rejected this client secret; check it and paste it again")
	}
	return refused(answer, "Microsoft refused the app a token (%s); check its tenant ID, client ID and client secret",
		cmp.Or(code, answer.ErrorCode, answer.Response.Status))
}
