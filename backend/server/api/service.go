package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	foundryagent "github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/gmail"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/integration"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch"
	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundryreadv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundryread/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/lru"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	"github.com/helixdb/helix-foundry/backend/slack"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/ai/detect"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// Service implements FoundryService and FoundryEventsService.
type Service struct {
	deps *runtimeDeps
	// foundryRead is the connection to foundry-read, closed by Close; nil without one.
	foundryRead *grpc.ClientConn
	// loadDocuments keeps what a busy load made of its documents a few
	// seconds, for the callers that poll it.
	loadDocuments loadDocumentSets
	// routes and definitions keep what reads of stored versions need of them
	// (documentRoutes, readDefinitionOf), which never changes.
	routes      *lru.Cache[keptRoutes]
	definitions *lru.Cache[readDefinition]
	// slackFeed holds the slots and installs of Slack's channel events.
	slackFeed slackFeedIntake
	// relay paces the calls linked installs make to Slack through it.
	relay relayLimits
}

var (
	_ foundryv1.FoundryServiceServer       = (*Service)(nil)
	_ foundryv1.FoundryEventsServiceServer = (*Service)(nil)
)

// runtimeDeps is the service's resolved dependency set.
type runtimeDeps struct {
	Cfg *config.Config
	DB  foundrystore.Store
	// Plans is nil where no plan is sold.
	Plans ports.Plans
	// Catalog is the plan catalog, set whether or not any plan is sold.
	Catalog          *foundryplan.Catalog
	ConnectorCatalog *connector.Catalog
	// ConnectorKeys seals connector credentials and workspaces' model keys.
	ConnectorKeys *secretbox.Keyring
	// AI is the deployment's foundry.ai: the default and the kinds offered.
	AI *ai.Deployment
	// AIPlans is workspaces' plans as Plans says them, each kept a while:
	// whether one may bring its own model key, which the AI settings page
	// polls, and how much AI it includes.
	AIPlans *ai.Plans
	// Allowance records what the API's own model calls cost, and says
	// whether a workspace has any AI left.
	Allowance *allowance.Meter
	// AIResolver resolves the hosts of model endpoints owners type, which a
	// save refuses when they resolve inward; nil is the system's.
	AIResolver *net.Resolver
	// Documents is nil without a data bucket; the document routes are then Unavailable.
	Documents foundryDocumentStore
	// GenerationTitles titles ontology generations through foundry-read; without
	// it, with the goal's first sentence.
	GenerationTitles *drafting.Titler
	// FoundryRead reads Foundry loads; nil without backend.foundry_read.address,
	// and graph reads are then Unavailable.
	FoundryRead foundryreadv1.FoundryReadClient
	// EventSends is the in-memory state of event sources' sends, and their
	// batch objects' store; nil without a data bucket, and sends are then
	// Unavailable.
	EventSends *eventSends
	// GatewayLimits are the rates of Helix Gateways' requests to SharePoint
	// Server connections.
	GatewayLimits *gatewayLimits
	Databases     ports.Databases
	Graph         ports.GraphReader
	People        ports.People
	// Accounts is nil where no connector signs in.
	Accounts ports.ProviderAccounts
	// LocalAI is nil hosted.
	LocalAI *detect.Detector
	// AgentSessions is nil where the host opens no sessions for the Assistant.
	AgentSessions integration.SessionHost
	// AgentHosts is nil where no helper runs the Assistant's threads.
	AgentHosts foundryagent.HostRegistry
	// AgentHostURL is the pair command's --foundry; empty for the helper's
	// default.
	AgentHostURL string
	// Slack calls Slack's Web API for Connectors › Slack (never for
	// ReceiveSlackRequest), and SlackURL is Slack's web origin, whose OAuth
	// page an install starts at.
	Slack    *slack.Client
	SlackURL string
	// Gmail signs people in to their own Gmail (foundry.gmail), and revokes
	// that wherever the setting is off too.
	Gmail *gmail.Client
	// Emails is nil only where Slack accounts aren't linked: foundry.slack
	// off, or a standalone install (New).
	Emails UserEmails
	// BotCredentials is nil where bot mode is refused (a standalone install).
	BotCredentials ports.BotCredentials
	// Relay is nil hosted, where a standalone install's relay methods are
	// refused.
	Relay RelayLinker
	// Sites reads a company's website for its research
	// (companyresearch.Fetcher); ResearchModels binds its model calls, nil
	// llm.NewFor. Tests replace both.
	Sites interface {
		Fetch(ctx context.Context, domain string) companyresearch.Site
	}
	ResearchModels func(r ai.Resolved, catalog *ai.Catalog, role ai.Role) (llm.Binding, error)
}

// New builds the API: its connector keyring and catalog, AI deployment,
// plan catalog, foundry-read client (connected lazily) and event sends. A
// hosted API with foundry.slack enabled needs Deps.Emails, without which no
// Slack account could be linked.
func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Cfg == nil {
		return nil, errors.New("api: store and configuration are required")
	}
	cfg := d.Cfg
	if cfg.Foundry.Slack.Enabled && !cfg.Host.Local && d.Emails == nil {
		return nil, errors.New("api: foundry.slack is enabled but the host reads no user's email (Deps.Emails): " +
			"no Slack account could be linked")
	}
	connectorKeys, err := connector.NewKeyring(cfg.Foundry.Connectors)
	if err != nil {
		return nil, err
	}
	if cfg.Foundry.Gmail.On() && (connectorKeys == nil || d.People == nil) {
		return nil, errors.New("api: foundry.gmail lists workspaces but the host gives no people (Deps.People) or no connector keyring: " +
			"no one's Gmail could be connected")
	}
	aiDeployment, err := ai.NewDeployment(cfg)
	if err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}
	var connectorCatalog *connector.Catalog
	if connectorKeys != nil {
		// The API only tests and discovers: its events kind reads no batches.
		endpoints := connector.DefaultEndpoints()
		endpoints.GitHubAppInstall = cfg.Foundry.Connectors.GitHubAppInstallURL
		connectorCatalog = connector.NewCatalog(endpoints,
			connector.Guard{AllowPrivate: cfg.Foundry.Connectors.AllowPrivateHosts}, connector.NewS3Options(cfg, d.AWS), connector.EventsOptions{}).
			Offering(cfg.Foundry.Connectors.Kinds)
	}
	catalog, err := foundryplan.NewCatalog(cfg.Billing.Plans)
	if err != nil {
		return nil, err
	}
	slackURL := strings.TrimRight(d.SlackURL, "/")
	if slackURL == "" {
		slackURL = defaultSlackURL
	}
	slackLimiter, err := slack.NewLimiter(slackAPIShare)
	if err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}
	slackClient, err := slack.NewClient(slack.ClientOptions{BaseURL: slackURL + "/api", Limiter: slackLimiter})
	if err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}
	aiPlans := ai.NewPlans(d.Plans)
	s := &Service{routes: lru.New[keptRoutes](keptVersionRoutes, nil), definitions: lru.New(keptDefinitionBytes, readDefinition.size), deps: &runtimeDeps{
		Cfg: cfg, DB: d.DB, Plans: d.Plans, Catalog: catalog, ConnectorCatalog: connectorCatalog, ConnectorKeys: connectorKeys,
		AI: aiDeployment, AIPlans: aiPlans, Allowance: allowance.NewMeter(cfg.Billing, d.DB, aiPlans), Databases: d.Databases, Graph: d.Graph, People: d.People, Accounts: d.Accounts,
		LocalAI: d.LocalAI, AgentSessions: d.AgentSessions, AgentHosts: d.AgentHosts, AgentHostURL: d.AgentHostURL,
		Slack: slackClient, SlackURL: slackURL, Emails: d.Emails, BotCredentials: d.BotCredentials, Relay: d.Relay,
		Gmail: gmail.New(cfg.Foundry.Gmail.ClientID, cfg.Foundry.Gmail.ClientSecret, cfg.Foundry.Gmail.SiteURL),
		Sites: companyresearch.NewFetcher(), GatewayLimits: newGatewayLimits(cfg.Foundry.Events),
	}}
	if d.Documents != nil {
		s.deps.Documents = d.Documents
	}
	if bucket := cfg.Foundry.Sync.DataBucket; bucket != "" {
		// Event sources' batch objects share the bucket with the snapshots.
		s.deps.EventSends = newEventSends(cfg, snapshot.NewS3(objectstore.Or(d.Objects, d.AWS).API, bucket), time.Now)
	}
	if addr := cfg.Read.Address; addr != "" {
		// Connects lazily: foundry-read may start after the API.
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, fmt.Errorf("api: foundry-read client for %s: %w", addr, err)
		}
		s.foundryRead, s.deps.FoundryRead = conn, foundryreadv1.NewFoundryReadClient(conn)
	}
	// foundry-read writes titles on each workspace's AI setting: the API
	// makes no model call.
	s.deps.GenerationTitles = drafting.NewTitler(s.deps.FoundryRead, d.Logger)
	return s, nil
}

// Register serves FoundryService and FoundryEventsService on srv, every call
// through the access check (authorize), and its answer without what work cost
// where a plan includes it (costless). Install ActorInterceptor on srv, and
// keep srv off any public network: every call is trusted as its Actor.
func (s *Service) Register(srv *grpc.Server) {
	srv.RegisterService(guarded(guarded(&foundryv1.FoundryService_ServiceDesc, s.costless), s.authorize), s)
	srv.RegisterService(guarded(&foundryv1.FoundryEventsService_ServiceDesc, s.authorize), s)
}

// Close closes the foundry-read connection.
func (s *Service) Close() error {
	if s.foundryRead == nil {
		return nil
	}
	return s.foundryRead.Close()
}
