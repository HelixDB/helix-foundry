// Package api serves Foundry's API, helix.foundry.v1.FoundryService and the
// internal helix.foundry.v1.FoundryEventsService, over Foundry's store and
// the ports its host implements. It trusts the ports.Actor on each call's
// context: a front end authenticates and authorizes the caller first.
package api

import (
	"context"
	"log/slog"

	"github.com/aws/aws-sdk-go-v2/aws"

	foundryagent "github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/ai/detect"
)

// Deps is what the API needs from its host. The API builds the rest itself
// from Cfg: the connector catalog and keyring, the AI deployment, the plan
// catalog, and its foundry-read client (Cfg.Read).
type Deps struct {
	Cfg    *config.Config
	Logger *slog.Logger
	DB     store.Store
	// AWS is the identity Foundry's own buckets are reached with (event
	// sends' snapshots); connectors' buckets build their own clients.
	AWS aws.Config
	// Objects is Foundry's bucket when the host keeps it elsewhere than
	// S3 (an install on Azure); nil, the bucket is the S3 store AWS reaches.
	Objects *objectstore.Store
	// Documents keeps uploaded documents; nil without a data bucket, and the
	// document routes are then Unavailable.
	Documents *document.Store
	// Plans is nil where no plan is sold: every workspace reads as the
	// catalog's free plan, and checkout, cancel and resume are refused.
	Plans     ports.Plans
	Databases ports.Databases
	Graph     ports.GraphReader
	People    ports.People
	// Accounts keeps the provider accounts connectors sign in with; nil where
	// none do, and every connector then takes a key.
	Accounts ports.ProviderAccounts
	// LocalAI is a local install's look at the model servers on its machine:
	// it finds the install's default again, and lists an Ollama server's
	// models. nil hosted, where DetectFoundryAIDefault and
	// ListFoundryOllamaModels are refused.
	LocalAI *detect.Detector
	// AgentSessions opens a person's tools for the Assistant's clicks
	// (execute and refresh); nil where the host has none, and those are then
	// Unavailable.
	AgentSessions integration.SessionHost
	// AgentHosts is a local install's helpers, which run the Assistant's
	// threads on the owner's Claude Code or Codex subscription; nil hosted,
	// where every thread runs on the worker and the runtime routes are
	// refused.
	AgentHosts foundryagent.HostRegistry
	// AgentHostURL is where a helper on the owner's machine reaches the
	// install's integration listener, when not at the helper's default
	// (agent.DefaultHelperFoundry): the pair command names it.
	AgentHostURL string
	// BotCredentials makes the service credentials a Slack install's bot
	// mode acts as; nil where the host has none (a standalone install), and
	// bot mode is then refused.
	BotCredentials ports.BotCredentials
	// SlackURL is Slack's web origin, https://slack.com when empty: an
	// install of the Slack app starts at its /oauth/v2/authorize, and the
	// Web API is under its /api. Tests point it at a fake Slack.
	SlackURL string
	// Relay is a standalone install's link to Helix's Slack relay (package
	// local/relay); nil hosted, where the install's relay methods are
	// refused (FOUNDRY_RELAY_LOCAL_ONLY).
	Relay RelayLinker
	// Emails reads users' email addresses: linking a Slack account needs its
	// Slack email to be its Foundry user's. A hosted API with foundry.slack
	// enabled needs it (New refuses to start without it); a standalone
	// install leaves it nil, since its front end refuses every Slack method
	// until Slack reaches it through Helix's relay.
	Emails UserEmails
}

// UserEmails reads users' email addresses.
type UserEmails interface {
	// UserEmail is userID's address; store.ErrNotFound when the user is
	// gone or has none.
	UserEmail(ctx context.Context, userID string) (string, error)
}
