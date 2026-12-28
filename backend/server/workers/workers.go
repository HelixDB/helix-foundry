// Package workers lists Foundry's background workers, so a host installs them
// by name without importing each one: a new worker is added here, and every
// host that lists its name runs it.
package workers

import (
	foundryagentworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-agent-worker"
	foundryaskworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-ask-worker"
	foundryautomationworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-automation-worker"
	foundrydocumentworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-document-worker"
	foundryenrichmentworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-enrichment-worker"
	foundrygraphworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-graph-worker"
	foundryhealworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-heal-worker"
	foundrynotifyworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-notify-worker"
	foundryontologyworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-ontology-worker"
	foundryslackworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-slack-worker"
	foundrysyncworker "github.com/helixdb/helix-foundry/backend/server/workers/foundry-sync-worker"
)

// Worker is one background worker: the name a deployment lists it by (its
// package's Name), and its constructor, which a host's container calls with
// the worker's Deps and which returns a worker built on server/workers/kit.
type Worker struct {
	Name string
	New  any
}

// All is every worker, in the order a host installs them. A worker whose
// feature is off (foundry.agent, foundry.automations, foundry.slack,
// foundry.heal) does nothing where it is listed, so a role's tasks hold in
// every environment.
func All() []Worker {
	return []Worker{
		{foundrysyncworker.Name, foundrysyncworker.New},
		{foundrydocumentworker.Name, foundrydocumentworker.New},
		{foundrynotifyworker.Name, foundrynotifyworker.New},
		{foundryontologyworker.Name, foundryontologyworker.New},
		{foundrygraphworker.Name, foundrygraphworker.New},
		{foundryaskworker.Name, foundryaskworker.New},
		{foundryenrichmentworker.Name, foundryenrichmentworker.New},
		{foundryagentworker.Name, foundryagentworker.New},
		{foundryautomationworker.Name, foundryautomationworker.New},
		{foundryslackworker.Name, foundryslackworker.New},
		{foundryhealworker.Name, foundryhealworker.New},
	}
}
