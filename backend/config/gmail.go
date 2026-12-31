package config

import (
	"fmt"
	"slices"
	"strings"
)

// GmailConfig is Founder's live reading of each person's own Gmail
// (foundry.gmail), off for every workspace it doesn't list: a hosted
// deployment's only, through one Google OAuth client of its own.
type GmailConfig struct {
	// Workspaces are the workspace ids whose people may connect their Gmail;
	// empty, the default, is none, and nothing names them all.
	Workspaces []string `koanf:"workspaces"`
	// ClientID and ClientSecret are the Google OAuth client's.
	ClientID     string `koanf:"client_id"`
	ClientSecret string `koanf:"client_secret"`
	// SiteURL is the Foundry site's origin, whose /gmail/connected Google
	// returns a sign-in to.
	SiteURL string `koanf:"site_url"`
	// Send lets Founder draft emails for those people, and each of them send
	// one from its card: Google asks them for permission to send (the scope
	// gmail.compose, which the OAuth client must list) at their first.
	Send bool `koanf:"send"`
}

// Offered reports whether workspaceID's people may connect their Gmail and
// have Founder read it: only a workspace the list names (unlike
// SlackConfig.InstallAllowed, an empty list is nobody).
func (g GmailConfig) Offered(workspaceID string) bool {
	return slices.Contains(g.Workspaces, workspaceID)
}

// Sends reports whether workspaceID's people may send what Founder drafts.
func (g GmailConfig) Sends(workspaceID string) bool { return g.Send && g.Offered(workspaceID) }

// On reports whether any workspace is offered Gmail, so the API and the
// agent worker need what reading it takes.
func (g GmailConfig) On() bool { return len(g.Workspaces) > 0 }

// validate checks what the API and the agent worker read while a workspace
// is listed; agent is foundry.agent, whose turns read the mail.
func (g GmailConfig) validate(roles Roles, agent AssistantConfig) error {
	if !g.On() || !roles.API && !roles.AgentWorker {
		return nil
	}
	for i, id := range g.Workspaces {
		switch {
		case strings.TrimSpace(id) != id || id == "":
			return fmt.Errorf("foundry.gmail.workspaces[%d] %q must be a workspace id, with no spaces", i, id)
		case slices.Contains(g.Workspaces[:i], id):
			return fmt.Errorf("foundry.gmail.workspaces lists %q twice", id)
		}
	}
	for _, required := range []struct{ name, value string }{
		{"client_id", g.ClientID}, {"client_secret", g.ClientSecret}, {"site_url", g.SiteURL},
	} {
		if strings.TrimSpace(required.value) == "" {
			return fmt.Errorf("foundry.gmail.%s must be set when foundry.gmail.workspaces lists any", required.name)
		}
	}
	switch origin, err := validatedApplicationOrigin(g.SiteURL); {
	case err != nil:
		return fmt.Errorf("foundry.gmail.site_url: %w", err)
	case origin != g.SiteURL:
		return fmt.Errorf("foundry.gmail.site_url %q must be an origin, such as https://foundry.helix-db.com, with no path", g.SiteURL)
	case !agent.Enabled:
		return fmt.Errorf("foundry.gmail needs foundry.agent.enabled: only Founder reads a person's Gmail")
	}
	return nil
}
