package main

import (
	"fmt"
	"log/slog"

	"github.com/aws/aws-sdk-go-v2/aws"
	"go.uber.org/dig"

	foundryconfig "github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/syncer"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	foundryreadservice "github.com/helixdb/helix-foundry/backend/server/services/foundry-read"
	foundryworkers "github.com/helixdb/helix-foundry/backend/server/workers"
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
	"github.com/helixdb/helix-foundry/backend/slack/slackbot"
	"github.com/helixdb/helix-foundry/backend/store"
)

// installs says whether an install runs the worker named name, of the
// module's list (server/workers). The workers of syncs, documents, drafts,
// loads and questions always run, beside foundry-read, which the API asks for
// graph reads and titles. Self-healing's, Founder's, the automations' and the
// Slack bot's follow their feature's switch (heal is off by default; the
// other three are on in the image's foundry.yaml), and the emails' worker
// runs with local.mail. People enrichment's never does: an install has no
// lookup provider. known is false for a worker this has no rule for, which
// stops the build: a worker added to the module's list joins an install, or
// stays out, on purpose.
func installs(name string, cfg *foundryconfig.Config, mail bool) (run, known bool) {
	switch name {
	case foundrysyncworker.Name, foundrydocumentworker.Name, foundryontologyworker.Name, foundrygraphworker.Name, foundryaskworker.Name:
		return true, true
	case foundryhealworker.Name:
		return cfg.Foundry.Heal.Enabled, true
	case foundryagentworker.Name:
		return cfg.Foundry.Agent.Enabled, true
	case foundryautomationworker.Name:
		return cfg.Foundry.Automations.Enabled, true
	case foundryslackworker.Name:
		return cfg.Foundry.Slack.Enabled, true
	case foundrynotifyworker.Name:
		return mail, true
	case foundryenrichmentworker.Name:
		return false, true
	}
	return false, false
}

// buildWorkers builds foundry-read and the workers from what the install
// provides them: Foundry's configuration, the logger, the health, the store,
// the object store (objects on Azure, else awsCfg's), the databases, who the
// install's people are (people: the ask worker matches a grantee to its
// sources by email), and, with Slack on, the way to Slack through Helix's
// relay (relayed), for the Slack bot and the Slack data connector's syncs,
// and with local.mail, the mail, for the foundry-notify-worker, which runs
// only then. Nothing else is
// provided, so the optional ports an install lacks are nil: no plan is sold
// (PlanReader) and nothing is boosted (Boosts).
func buildWorkers(cfg *foundryconfig.Config, logger *slog.Logger, probes *probes, st store.Store, awsCfg aws.Config, objects *objectstore.Store,
	dbs ports.Databases, people ports.People, sessions integration.SessionHost, relayed *slackbot.Relayed, mail ports.Mail) ([]component, error) {
	c := dig.New()
	for _, provide := range []any{
		func() *foundryconfig.Config { return cfg },
		func() *slog.Logger { return logger },
		func() endpoint.Health { return probes },
		func() store.Store { return st },
		func() aws.Config { return awsCfg },
		func() ports.Databases { return dbs },
		func() ports.People { return people },
		func() integration.SessionHost { return sessions },
	} {
		if err := c.Provide(provide); err != nil {
			return nil, err
		}
	}
	// On Azure the workers keep their objects in its container; elsewhere
	// they reach the store awsCfg addresses (objectstore.Or).
	if objects != nil {
		if err := c.Provide(func() *objectstore.Store { return objects }); err != nil {
			return nil, err
		}
	}
	if relayed != nil {
		for _, provide := range []any{
			func() *slackbot.Relayed { return relayed },
			func() syncer.SlackCallers { return relayed.Callers },
		} {
			if err := c.Provide(provide); err != nil {
				return nil, err
			}
		}
	}
	if mail != nil {
		if err := c.Provide(func() ports.Mail { return mail }); err != nil {
			return nil, err
		}
	}
	// Host.SendsMail is what the API says of email: the worker runs exactly
	// when it says so.
	if (mail != nil) != cfg.Host.SendsMail() {
		return nil, fmt.Errorf("build workers: the mail (%t) and Host.SendsMail (%t) disagree", mail != nil, cfg.Host.SendsMail())
	}
	constructors := []any{foundryreadservice.New}
	for _, w := range foundryworkers.All() {
		run, known := installs(w.Name, cfg, mail != nil)
		if !known {
			return nil, fmt.Errorf("build workers: nothing says whether an install runs %s", w.Name)
		}
		if run {
			constructors = append(constructors, w.New)
		}
	}
	for _, constructor := range constructors {
		if err := c.Provide(constructor, dig.Group("components"), dig.As(new(component))); err != nil {
			return nil, err
		}
	}
	var parts []component
	err := c.Invoke(func(in struct {
		dig.In
		Parts []component `group:"components"`
	}) {
		parts = in.Parts
	})
	if err != nil {
		return nil, fmt.Errorf("build workers: %w", err)
	}
	return parts, nil
}
