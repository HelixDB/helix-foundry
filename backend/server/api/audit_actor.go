package api

import (
	"context"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditActor is who the audit log records the call on ctx as, false for a
// caller it can't name (an event source's sender, or no user and no
// credential), whose call goes on unrecorded. A step of an automation's
// run is the automation, for its owner, once the run is verified as this
// workspace's and that owner's; a run that doesn't verify is ignored, the
// call recorded as its user's (via_refused_total). Here via only
// attributes; what a person's own site alone may do reads it too (onSite).
func (s *Service) auditActor(ctx context.Context, workspaceID string) (audit.Actor, bool) {
	a := actor(ctx)
	if a.Via == ports.ViaAutomation {
		if run, ok := s.auditRun(ctx, a, workspaceID); ok {
			return run, true
		}
		auditViaRefused.Inc()
		a.Via, a.AutomationRunID = ports.ViaUnspecified, ""
	}
	return auditActorOf(a, access.CallerFrom(ctx))
}

// auditRun is a's automation run as the actor of its step: the run must be
// workspaceID's and its owner a's user.
func (s *Service) auditRun(ctx context.Context, a ports.Actor, workspaceID string) (audit.Automation, bool) {
	if a.AutomationRunID == "" || a.UserID == "" || workspaceID == "" {
		return audit.Automation{}, false
	}
	run, err := s.deps.DB.GetFoundryAutomationRun(ctx, workspaceID, a.AutomationRunID)
	if err != nil || run.WorkspaceID != workspaceID || run.OwnerUserID != a.UserID {
		return audit.Automation{}, false
	}
	return audit.Automation{ID: run.AutomationID, RunID: run.ID, OwnerUserID: a.UserID}, true
}

// auditActorOf is the stored actor of a call by a, whose caller is c,
// other than a verified automation run's step (auditActor): an agent key
// by how it came (Founder, Slack, the MCP, or its own API calls, a
// workspace-scoped Slack bot's being Slack's), a person likewise (Founder,
// Slack, the MCP, else the app); false for an event source's sender and a
// call with neither user nor credential.
func auditActorOf(a ports.Actor, c access.Caller) (audit.Actor, bool) {
	switch a.Source {
	case ports.SourceUnspecified, ports.SourceEventSource:
		return nil, false
	case ports.SourceUser, ports.SourceMCP, ports.SourceGrantee:
	default:
		panic(fmt.Sprintf("api: an actor's source %d", a.Source))
	}
	if a.ServiceCredentialID != "" {
		_, reader := c.(access.Reader)
		source := audit.KeyAPI
		switch {
		case a.Via == ports.ViaFounder:
			source = audit.KeyFounder
		case a.Via == ports.ViaSlack || reader:
			source = audit.KeySlack
		case a.Source == ports.SourceMCP:
			source = audit.KeyMCP
		}
		return audit.AgentKey{ID: a.ServiceCredentialID, Source: source}, true
	}
	if a.UserID == "" {
		return nil, false
	}
	switch a.Via {
	case ports.ViaFounder:
		return audit.User{ID: a.UserID, Source: audit.UserFounder}, true
	case ports.ViaSlack:
		return audit.User{ID: a.UserID, Source: audit.UserSlack}, true
	case ports.ViaMCP:
		return audit.User{ID: a.UserID, Source: audit.UserMCP}, true
	case ports.ViaUnspecified, ports.ViaAutomation:
		// An automation's step reaches here only unverified: its user's own.
	default:
		panic(fmt.Sprintf("api: an actor's via %d", a.Via))
	}
	if a.Source == ports.SourceMCP {
		return audit.User{ID: a.UserID, Source: audit.UserMCP}, true
	}
	return audit.User{ID: a.UserID, Source: audit.UserApp}, true
}
