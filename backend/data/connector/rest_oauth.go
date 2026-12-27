package connector

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

func (t restToken) takes(secret string) bool {
	parts := strings.SplitN(secret, ":", 3)
	if t.Grant == "refresh_token" {
		return len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != ""
	}
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}

// signIn exchanges the credential for an access token, good until r.renew.
// A provider that replaces the refresh token on use is refused: the
// credential is never rewritten, so the next sync would hold a dead one. This
// exchange has used the token by then, which the refusal says.
func (r *restRead) signIn(ctx context.Context) error {
	t := r.settings.Token
	id, rest, _ := strings.Cut(r.src.Secret, ":")
	secret, refresh, _ := strings.Cut(rest, ":")
	form := url.Values{"grant_type": {t.Grant}}
	if t.Grant == "refresh_token" {
		form.Set("refresh_token", refresh)
	}
	if t.Scope != "" {
		form.Set("scope", t.Scope)
	}
	if t.ClientAuth != "basic" {
		form.Set("client_id", id)
		form.Set("client_secret", secret)
	}
	asked := time.Now()
	status, header, response, err := fetchLimited(ctx, r.k.http, time.Minute, nil, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, r.settings.URL+t.Path, strings.NewReader(form.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", "Helix Foundry")
		if t.ClientAuth == "basic" {
			// RFC 6749 2.3.1: form-encoded before the basic encoding.
			req.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(secret))
		}
		readOnly(req)
		return req, nil
	})
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return refused(nil, "REST token request could not be completed")
	case status == http.StatusTooManyRequests || status == http.StatusForbidden && (header.Get("Retry-After") != "" || spent(header)):
		lift := rateLimitOf(header)
		if lift == nil {
			lift = &RateLimitError{Until: time.Now().Add(time.Minute)}
		}
		return refused(lift, "REST source rate limited the token request")
	case status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden:
		return rejectedCredential("REST source", nil, "REST source refused to issue an access token; check the credential, grant and scope")
	case status != http.StatusOK:
		return refused(nil, "REST token request returned HTTP %d", status)
	}
	answer := gjson.ParseBytes(response)
	token := answer.Get("access_token").Str
	if !gjson.ValidBytes(response) || token == "" {
		return refused(nil, "REST token response holds no access_token")
	}
	if next := answer.Get("refresh_token").Str; t.Grant == "refresh_token" && next != "" && next != refresh {
		return rejectedCredential("REST source", nil, "REST source replaces its refresh token on every use, which this connector does not support. "+
			"The refresh token you entered has now been used and may no longer work: get a new one from the provider for whatever else needs it, and never share one with another tool")
	}
	// Renew a minute early. Without expires_in, wait for the source's 401.
	life := time.Duration(answer.Get("expires_in").Int()) * time.Second
	if life <= 0 {
		life = 24 * time.Hour
	}
	r.token, r.renew = token, asked.Add(life-time.Minute)
	return nil
}
