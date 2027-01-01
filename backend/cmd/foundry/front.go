package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"

	foundryagent "github.com/helixdb/helix-foundry/backend/agent"
	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/host/local"
	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/host/local/relay"
	"github.com/helixdb/helix-foundry/backend/host/local/signin"
	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/server/api"
	"github.com/helixdb/helix-foundry/backend/server/endpoint"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/ai/detect"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// front is the install's front end: one gRPC server with the directory and
// FoundryService behind the site token, their REST gateway, which is all the
// site calls, and the MCP and HTTP Ask the owner's agents call beside it.
type front struct {
	ep  *endpoint.Endpoint
	api *api.Service
	// sessions open the owner's tools for the Assistant, in this process.
	sessions *local.AgentSessions
	// turns are the helpers' side of the Assistant's turns, nil while it is
	// off; hosts the install's helpers.
	turns  *foundryagent.Hosts
	hosts  *directory.Store
	logger *slog.Logger
}

// sweepUnclaimedEvery is how often the front end fails helpers' turns that
// no helper took (agent.Hosts.EndUnclaimed).
const sweepUnclaimedEvery = 30 * time.Second

// newFront builds the front end over the install's directory and Foundry's
// store, its objects kept in the install's bucket (foundry.sync.data_bucket;
// objects, on Azure, else the store awsCfg reaches),
// with the look for an AI default, if the install has one, and its link to
// Helix's Slack relay, if Slack is on (link).
// The site token's interceptor sets each call's Actor, so FoundryService is
// served without api.ActorInterceptor: nothing stands between the site and
// it.
func newFront(ctx context.Context, cfg *Config, logger *slog.Logger, probes *probes, directorySvc *directory.Service, dir *directory.Store,
	st store.Store, awsCfg aws.Config, objects *objectstore.Store, detector *detect.Detector, link *relay.Relay) (*front, error) {
	auth, err := local.NewAuthenticator(cfg.Local.SiteToken, dir, st, logger.With("component", "auth"))
	if err != nil {
		return nil, err
	}
	team := cfg.Local.Team.Enabled
	if team {
		// The token Founder's sessions call this process's own gRPC with: made
		// now, held only in memory.
		internal, err := randomHex()
		if err != nil {
			return nil, err
		}
		if err := auth.EnableTeam(local.TeamAuth{Sessions: dir, Idle: cfg.Local.Team.SessionIdle, Internal: internal}); err != nil {
			return nil, err
		}
	}
	fcfg := cfg.foundry()
	ep, err := endpoint.New(endpoint.Options{
		Name: "foundry", Logger: logger.With("service", "foundry"), Health: probes,
		GRPC: endpoint.GRPC{Listen: cfg.Local.Listen.GRPC, MaxRecvMsgMB: 16}, HTTP: endpoint.HTTP{Listen: cfg.Local.Listen.REST},
		Interceptor: auth, BuildGateway: true,
		// local/compose.yaml publishes REST on this machine's loopback for
		// agents and the Assistant's helper; the probes stay on the health
		// listener (serve), which isn't published.
		NoProbes: true,
	})
	if err != nil {
		return nil, err
	}
	// The Assistant's tools call this front end's gRPC as the owner, as the
	// MCP's do; its clicks run them from the API, its turns from the worker.
	sessions := local.NewAgentSessions(auth, local.LocalService(dir, ep.GatewayConn, fcfg.Foundry.Documents, fcfg.Foundry.Automations.Enabled, cfg.Local.SiteOrigin,
		logger.With("component", "agent")), foundryv1.NewFoundryServiceClient(ep.GatewayConn), directoryv1.NewDirectoryServiceClient(ep.GatewayConn),
		cfg.Local.SiteToken)
	dbs := local.Databases{Directory: dir, HelixURL: cfg.Local.HelixURL}
	// A nil link must stay a nil interface: the API refuses the relay's
	// methods without one.
	var linker api.RelayLinker
	if link != nil {
		linker = link
	}
	foundrySvc, err := api.New(api.Deps{
		Cfg: fcfg, Logger: logger.With("service", "foundry"), DB: st, AWS: awsCfg, Objects: objects,
		Documents: document.On(objectstore.Or(objects, awsCfg), fcfg.Foundry.Sync.DataBucket),
		Databases: dbs,
		Graph:     local.GraphReader{Directory: directorySvc}, People: local.People{Directory: dir, Team: team},
		LocalAI: detector, AgentSessions: sessions, AgentHosts: dir,
		AgentHostURL: fmt.Sprintf("http://127.0.0.1:%d", cfg.Local.MCPPort), Relay: linker,
	})
	if err != nil {
		_ = ep.GracefulStop(ctx)
		return nil, err
	}
	f := &front{ep: ep, api: foundrySvc, sessions: sessions, hosts: dir, logger: logger.With("component", "agent")}
	// A workspace's delete stops and removes Foundry's side of it.
	directorySvc.EnableDeletes(local.FoundryWorkspaces{Store: st})
	// The directory's changes (members, keys, workspaces) are in the
	// workspace's audit log, as FoundryService's are.
	ep.GRPC.RegisterService(foundrySvc.Audited(&directoryv1.DirectoryService_ServiceDesc), directorySvc)
	foundrySvc.Register(ep.GRPC)
	for _, register := range []func(context.Context, *runtime.ServeMux, *grpc.ClientConn) error{
		directoryv1.RegisterDirectoryServiceHandler, foundryv1.RegisterFoundryServiceHandler,
	} {
		if err := register(ctx, ep.Gateway, ep.GatewayConn); err != nil {
			_ = f.Stop(ctx)
			return nil, err
		}
	}
	// The helpers on the owner's machine run the Assistant's threads on their
	// CLIs' subscriptions, and call back to this listener (host/local/agent_host.go).
	// A team install runs no helpers: Founder runs on the workspace's model.
	var turns *foundryagent.Hosts
	if fcfg.Foundry.Agent.Enabled && !team {
		keys, err := connector.NewKeyring(fcfg.Foundry.Connectors)
		if err != nil {
			_ = f.Stop(ctx)
			return nil, err
		}
		// A helper's chat is titled on the workspace's own model provider,
		// when it has one, as Foundry's worker titles its own.
		resolver, err := ai.NewResolver(fcfg, st, nil)
		if err != nil {
			_ = f.Stop(ctx)
			return nil, err
		}
		catalog, err := ai.VendoredCatalog()
		if err != nil {
			_ = f.Stop(ctx)
			return nil, err
		}
		titles := &foundryagent.Titler{DB: st, AI: resolver, Models: llm.NewFor, Catalog: catalog, Meter: allowance.NewMeter(fcfg.Billing, st, resolver.Plans),
			Monthly: func(now time.Time) model.Cap { return fcfg.FoundryAt(now).Agent.MonthlyMicros() }, Now: time.Now}
		turns = &foundryagent.Hosts{DB: st, Sessions: sessions, Keys: keys, Databases: dbs, Cfg: fcfg.Foundry.Agent, Now: time.Now, Titles: titles}
		f.turns = turns
	}
	integrations := local.IntegrationHandler(auth, dir, ep.GatewayConn, fcfg.Foundry.Documents, fcfg.Foundry.Automations.Enabled, cfg.Local.SiteOrigin, turns, logger.With("component", "integration"))
	for _, pattern := range []string{
		"POST /v1/workspaces/{workspaceId}/service-credentials",
		"GET /v1/workspaces/{workspaceId}/service-credentials",
		"DELETE /v1/workspaces/{workspaceId}/service-credentials/{id}",
	} {
		ep.RegisterHTTPHandler(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			ep.Gateway.ServeHTTP(w, r)
		}))
	}
	mountIntegrations(ep, integrations)
	if team {
		signIn, err := signin.New(signin.Config{
			Issuer: cfg.Local.Team.OIDC.Issuer, ClientID: cfg.Local.Team.OIDC.ClientID, ClientSecret: cfg.oidcClientSecret(),
			SecretName: cfg.cloudSecrets().oidcClientSecret, Scopes: cfg.Local.Team.OIDC.Scopes, SiteOrigin: cfg.Local.SiteOrigin,
			SiteToken: cfg.Local.SiteToken, SessionMax: cfg.Local.Team.SessionMax, Policy: cfg.teamPolicy(), Store: dir,
			Logger: logger.With("component", "signin"),
		})
		if err != nil {
			_ = f.Stop(ctx)
			return nil, err
		}
		signIn.Register(func(pattern string, h http.Handler) { ep.RegisterHTTPHandler(pattern, h) })
	}
	return f, nil
}

// mountIntegrations puts local MCP, the integration HTTP API and the helpers'
// routes on the REST listener. The API lists ontologies at /v1/ontologies,
// which the subtree /v1/ontologies/ alone doesn't match: ServeMux would
// redirect there, to a path the API answers with 404.
func mountIntegrations(ep *endpoint.Endpoint, integrations http.Handler) {
	ep.RegisterHTTPHandler("/mcp", integrations)
	ep.RegisterHTTPHandler("/v1/ontologies", integrations)
	ep.RegisterHTTPHandler("/v1/ontologies/", integrations)
	ep.RegisterHTTPHandler("/agent-host/", integrations)
}

func (f *front) Name() string { return "foundry" }

func (f *front) Start(ctx context.Context) error {
	if f.turns != nil {
		go f.sweepUnclaimed(ctx)
	}
	return f.ep.Serve(ctx)
}

// sweepUnclaimed fails, every sweepUnclaimedEvery until ctx ends, the
// helpers' turns that waited too long while no helper that runs them is
// online, so their threads don't wait for ever.
func (f *front) sweepUnclaimed(ctx context.Context) {
	tick := time.NewTicker(sweepUnclaimedEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := f.turns.EndUnclaimed(ctx, f.hosts); err != nil && ctx.Err() == nil {
			f.logger.Warn("agent: end unclaimed helper turns", "err", err)
		}
	}
}

func (f *front) Stop(ctx context.Context) error {
	return errors.Join(f.ep.GracefulStop(ctx), f.api.Close())
}
