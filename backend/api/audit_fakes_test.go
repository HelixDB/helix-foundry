package api

import (
	"context"

	"github.com/helixdb/helix-foundry/backend/audit"
)

// The package's other store fakes take the audit log's writes and keep
// none: their tests serve calls through the hook (served), which records
// every successful change. The audit log's own tests use auditStore.
func (*agentStore) AppendFoundryAuditEvent(context.Context, audit.Event) error      { return nil }
func (automationStore) AppendFoundryAuditEvent(context.Context, audit.Event) error { return nil }
func (aiStore) AppendFoundryAuditEvent(context.Context, audit.Event) error         { return nil }
func (suggestionStore) AppendFoundryAuditEvent(context.Context, audit.Event) error { return nil }
func (*researchStore) AppendFoundryAuditEvent(context.Context, audit.Event) error   { return nil }
func (connectorStore) AppendFoundryAuditEvent(context.Context, audit.Event) error  { return nil }
func (healStore) AppendFoundryAuditEvent(context.Context, audit.Event) error       { return nil }
func (reminderStore) AppendFoundryAuditEvent(context.Context, audit.Event) error   { return nil }
func (cardStore) AppendFoundryAuditEvent(context.Context, audit.Event) error       { return nil }
func (decisionStore) AppendFoundryAuditEvent(context.Context, audit.Event) error   { return nil }
func (*slackStore) AppendFoundryAuditEvent(context.Context, audit.Event) error      { return nil }
func (usageStore) AppendFoundryAuditEvent(context.Context, audit.Event) error      { return nil }
