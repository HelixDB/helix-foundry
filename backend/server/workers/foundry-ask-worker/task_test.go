package foundryaskworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/data/connector"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	"github.com/helixdb/helix-foundry/backend/internal/boost"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/ontology/engine/contracttest"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/helixgateway"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/secretbox"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// fakeAgent serves Ask over gRPC: ask runs each call; requests are what it
// got, and keys each call's model key metadata. GetInfo answers after
// infoDelay, as a sidecar still starting does.
type fakeAgent struct {
	agentv1.UnimplementedAgentServer
	mu        sync.Mutex
	info      *agentv1.GetInfoResponse
	infoDelay time.Duration
	ask       func(req string, stream agentv1.Agent_AskServer) error
	requests  []string
	keys      [][]string
	// probe answers each Probe; probes and probeKeys are what each got.
	probe     func(req string) (string, error)
	probes    []string
	probeKeys [][]string
}

func (f *fakeAgent) Probe(ctx context.Context, req *agentv1.ProbeRequest) (*agentv1.ProbeResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	f.probes = append(f.probes, req.GetRequestJson())
	f.probeKeys = append(f.probeKeys, md.Get(engine.ModelKeyHeader))
	probe := f.probe
	f.mu.Unlock()
	result, err := probe(req.GetRequestJson())
	if err != nil {
		return nil, err
	}
	return &agentv1.ProbeResponse{ResultJson: result}, nil
}

func (f *fakeAgent) GetInfo(context.Context, *agentv1.GetInfoRequest) (*agentv1.GetInfoResponse, error) {
	f.mu.Lock()
	info, delay := f.info, f.infoDelay
	f.mu.Unlock()
	time.Sleep(delay)
	return info, nil
}

func (f *fakeAgent) Ask(req *agentv1.AskRequest, stream agentv1.Agent_AskServer) error {
	md, _ := metadata.FromIncomingContext(stream.Context())
	f.mu.Lock()
	f.requests = append(f.requests, req.GetRequestJson())
	f.keys = append(f.keys, md.Get(engine.ModelKeyHeader))
	ask := f.ask
	f.mu.Unlock()
	return ask(req.GetRequestJson(), stream)
}

func (f *fakeAgent) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func startAgent(t *testing.T, agent *fakeAgent) *engine.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	agentv1.RegisterAgentServer(server, agent)
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(server.Stop)
	client, err := engine.Dial(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// memStore is the ontology, its tenant on a shared cluster, a ready load of
// version 3 drafted by a generation over Stripe's customers, and one answered
// question earlier in the thread. It records the attempt's events, boosts
// and outcome, in order in log.
// onPro stands in for Autumn: every workspace is on Foundry Pro, so its own
// provider runs.
type onPro struct{}

func (onPro) Status(context.Context, string) (foundryplan.Status, error) {
	return foundryplan.Status{Plan: &foundryplan.Plan{Code: "pro", AutumnPlanID: "foundry-pro", Rank: 1}, State: foundryplan.Paid{}}, nil
}

type memStore struct {
	mu         sync.Mutex
	ontology   *model.FoundryOntology
	tenant     *ports.Database
	load       *model.FoundryLoad
	version    *model.OntologyVersion
	generation *model.OntologyGeneration
	history    []*model.FoundryQuestion
	// threadScopes are what the thread's earlier questions say of where the
	// next reads, newest first; threadScopeErr fails reading them, and
	// threadScopeReads counts the reads.
	threadScopes     []model.ThreadScopeRow
	threadScopeErr   error
	threadScopeReads int
	// holdings are what each load holds, document by document, and seen what
	// each question that read part of its load read, and seenItems the
	// channels its documents were of.
	holdings  map[string]access.Holdings
	seen      map[string]*access.Inputs
	seenItems map[string][]access.ItemRef
	// olderLoads are loads other than the current ones, by load.
	olderLoads map[string]model.FoundryLoadInputs
	// cancelAfter cancels the question once that many appends stored events
	// (0: never): every write of its attempt then finds no lease.
	cancelAfter int
	cancelled   bool
	appends     int
	// appendErr fails the next append, once.
	appendErr error
	// acquireErr fails every boost.
	acquireErr error
	// releaseErr fails giving a question's reservation back; releases counts
	// the reservations given back.
	releaseErr error
	releases   int
	events     []json.RawMessage
	settled    []model.FoundryQuestionOutcome
	acquired   []model.FoundryLoadBoost
	released   []model.FoundryLoadBoost
	// log is the order of append, boost, read, unboost and settle.
	log    []string
	claims []*model.FoundryQuestion
	renews int
	// aiConfig is the workspace's AI setting; nil is Helix's Claude.
	aiConfig *model.FoundryAIConfig
	// grants and currentLoads are what a grantee's question is checked
	// against: the workspace's grants, and each ontology's current load.
	grants []model.FoundryAccessGrant
	// subgraphGrants are the workspace's subgraph grants, expanded at the
	// version of each ontology's current load (currentLoads).
	subgraphGrants []model.FoundryAccessSubgraphGrant
	currentLoads   map[string]model.FoundryLoadInputs
	// teams are each user's teams.
	teams map[string][]string
	// slack adds a Slack connection, conn-slack, whose source's permissions
	// sharing says, by reader's email ("agent" for no one).
	slack bool
	// crm says conn-crm, a connection the ontology read deals from, is live;
	// it is deleted otherwise, though the load still holds them.
	crm     bool
	sharing map[string][]model.FoundrySourceSharing
	// botScopes are the scopes of the workspace's Slack bot, by its key;
	// botErr fails reading them, and onBotScope runs first at each read (a
	// key's access being read), when set.
	botScopes  map[string]model.SlackBotScope
	botErr     error
	onBotScope func()
	// answerSettings are each workspace's answer settings (none: the
	// defaults); answerErr fails reading them.
	answerSettings map[string]model.FoundryAnswerSettings
	answerErr      error
	// reconciles are the versions ReconcileFoundryLoadMarker puts the load
	// at (a move it records), and reconciled the versions it was asked for.
	reconciles map[string]bool
	// limits are the workspace's ontology limits.
	limits     []model.FoundryAccessOntologyLimit
	reconciled []string
	// remaps are the versions the load's subgraph remaps from the version
	// its row names move it to, oldest first, in whatever state; filling
	// says a fill of the load moves it from that version too.
	// FoundryLoadRemapLabel answers the newest remap's version, "" when there
	// is none or a fill could be the marker's move instead, as the store
	// does; remapErr fails it.
	remaps   []string
	filling  bool
	remapErr error
}

// ReconcileFoundryLoadMarker answers reconciles, putting the load's row and
// marker at the version asked for, as the store drops a fold's lost move or
// follows a remap whose record was lost.
func (s *memStore) ReconcileFoundryLoadMarker(_ context.Context, loadID, storedVersion string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconciled = append(s.reconciled, storedVersion)
	ok := s.reconciles[storedVersion]
	var n int
	if _, err := fmt.Sscanf(storedVersion, "foundry-v%d", &n); ok && err == nil && s.load != nil && s.load.ID == loadID {
		s.load.Version, s.load.MarkerVersion = n, n
	}
	return ok, nil
}

func (s *memStore) FoundryLoadRemapLabel(context.Context, string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.remapErr != nil || s.filling || len(s.remaps) == 0 {
		return "", s.remapErr
	}
	return s.remaps[len(s.remaps)-1], nil
}

func (s *memStore) GetFoundryAnswerSettings(_ context.Context, workspaceID string) (model.FoundryAnswerSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answerErr != nil {
		return model.FoundryAnswerSettings{}, s.answerErr
	}
	if settings, ok := s.answerSettings[workspaceID]; ok {
		return settings, nil
	}
	return model.FoundryAnswerSettings{WorkspaceID: workspaceID}, nil
}

func (s *memStore) FoundrySlackBotScope(_ context.Context, _, credentialID string) (model.SlackBotScope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onBotScope != nil {
		s.onBotScope()
	}
	if s.botErr != nil {
		return nil, s.botErr
	}
	scope, ok := s.botScopes[credentialID]
	if !ok {
		return nil, foundrystore.ErrNotFound
	}
	return scope, nil
}

func (s *memStore) ListFoundryAccessOntologyLimits(context.Context, string) ([]model.FoundryAccessOntologyLimit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.limits), nil
}

func (s *memStore) SourceSharingFor(_ context.Context, _ string, reader *connector.Email) ([]model.FoundrySourceSharing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if reader == nil {
		return s.sharing["agent"], nil
	}
	return s.sharing[reader.String()], nil
}

func (s *memStore) GetActiveFoundryAIConfig(context.Context, string) (*model.FoundryAIConfig, error) {
	if s.aiConfig == nil {
		return nil, foundrystore.ErrNotFound
	}
	return s.aiConfig, nil
}

func (s *memStore) record(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, event)
}

func (s *memStore) GetFoundryOntology(_ context.Context, workspaceID, id string) (*model.FoundryOntology, error) {
	if s.ontology == nil || s.ontology.ID != id || s.ontology.WorkspaceID != workspaceID {
		return nil, foundrystore.ErrNotFound
	}
	return s.ontology, nil
}

func (s *memStore) Get(_ context.Context, id string) (ports.Database, error) {
	if s.tenant.TenantID != id {
		return ports.Database{}, foundrystore.ErrNotFound
	}
	return *s.tenant, nil
}

// List is the API's alone: nothing here lists databases.
func (*memStore) List(context.Context, []string) (map[string]ports.Database, error) {
	return nil, errors.New("unexpected list of databases")
}

func (s *memStore) Live(ctx context.Context, id string) (ports.Database, error) {
	return s.Get(ctx, id)
}

func (s *memStore) Endpoint(_ context.Context, _, path string) (string, error) {
	return "https://abc.cluster.example.com" + path, nil
}

func (s *memStore) GetFoundryLoad(_ context.Context, ontologyID, id string) (*model.FoundryLoad, error) {
	if s.load == nil || s.load.ID != id || s.load.OntologyID != ontologyID {
		return nil, foundrystore.ErrNotFound
	}
	return s.load, nil
}

func (s *memStore) GetOntologyVersion(_ context.Context, ontologyID, id string) (*model.OntologyVersion, error) {
	if s.version.ID != id || s.version.OntologyID != ontologyID {
		return nil, foundrystore.ErrNotFound
	}
	return s.version, nil
}

// GetOntologyVersionSubgraphs is the list the version was stored with.
func (s *memStore) GetOntologyVersionSubgraphs(ctx context.Context, ontologyID, id string) ([]model.OntologyVersionSubgraph, error) {
	v, err := s.GetOntologyVersion(ctx, ontologyID, id)
	if err != nil {
		return nil, err
	}
	return v.Subgraphs, nil
}

func (s *memStore) GetOntologyGeneration(_ context.Context, _, id string) (*model.OntologyGeneration, error) {
	if s.generation == nil || s.generation.ID != id {
		return nil, foundrystore.ErrNotFound
	}
	return s.generation, nil
}

func (s *memStore) ListConnectors(context.Context, string) ([]*model.Connector, error) {
	out := []*model.Connector{{ID: "conn-1", WorkspaceID: "ws-1", Kind: "stripe", Name: "Stripe"}}
	if s.crm {
		out = append(out, &model.Connector{ID: "conn-crm", WorkspaceID: "ws-1", Kind: "postgres", Name: "CRM"})
	}
	if s.slack {
		out = append(out, &model.Connector{ID: "conn-slack", WorkspaceID: "ws-1", Kind: "slack", Name: "Slack"})
	}
	return out, nil
}

// ListFoundryDocumentSets knows set-1, Contracts, and set-notes, a Granola
// connection's Notes.
func (s *memStore) ListFoundryDocumentSets(_ context.Context, workspaceID string) ([]*model.FoundryDocumentSet, error) {
	return []*model.FoundryDocumentSet{{ID: "set-1", WorkspaceID: workspaceID, Name: "Contracts"}, {ID: "set-notes", WorkspaceID: workspaceID,
		Name: "Notes", Owner: &model.FoundryDocumentSetOwner{ConnectorID: "conn-1", ConnectorName: "Team Granola", Stream: "notes"}}}, nil
}

func (s *memStore) ListFoundryLiveDocumentSetIDs(context.Context, string) ([]string, error) {
	return []string{"set-1", "set-notes"}, nil
}

// ListFoundryDocumentsByID knows one table file of set-1, orders.csv.
func (s *memStore) ListFoundryDocumentsByID(_ context.Context, workspaceID string, ids []string) (map[string]*model.FoundryDocument, error) {
	out := map[string]*model.FoundryDocument{}
	if slices.Contains(ids, "doc-csv") {
		out["doc-csv"] = &model.FoundryDocument{ID: "doc-csv", WorkspaceID: workspaceID, SetID: "set-1", Name: "orders.csv", MediaType: model.FoundryMediaCSV}
	}
	return out, nil
}

// GetOntologyVersionScope is the version's stored scope; a legacy one reads none here.
func (s *memStore) GetOntologyVersionScope(_ context.Context, ontologyID, id string) ([]string, error) {
	if s.version.ID != id || s.version.OntologyID != ontologyID {
		return nil, foundrystore.ErrNotFound
	}
	if s.version.DocumentSetIDs == nil {
		return []string{}, nil
	}
	return *s.version.DocumentSetIDs, nil
}

func (s *memStore) ListFoundryAccessSubgraphGrants(_ context.Context, _ string, principals []access.Principal) ([]model.FoundryAccessSubgraphGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []model.FoundryAccessSubgraphGrant
	for _, g := range s.subgraphGrants {
		if slices.Contains(principals, g.Principal) {
			out = append(out, g)
		}
	}
	return out, nil
}

func (s *memStore) ListFoundryCurrentLoadVersions(_ context.Context, _ string, ontologyIDs []string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for _, o := range ontologyIDs {
		if l, ok := s.currentLoads[o]; ok {
			out[o] = l.VersionID
		}
	}
	return out, nil
}

func (s *memStore) ListFoundryAccessGrants(_ context.Context, _ string, principals []access.Principal) ([]model.FoundryAccessGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []model.FoundryAccessGrant
	for _, g := range s.grants {
		if slices.Contains(principals, g.Principal) {
			out = append(out, g)
		}
	}
	return out, nil
}

func (s *memStore) ListFoundryCurrentLoadInputs(_ context.Context, _ string, ontologyIDs []string) (map[string]model.FoundryLoadInputs, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]model.FoundryLoadInputs{}
	for _, id := range ontologyIDs {
		if l, ok := s.currentLoads[id]; ok {
			out[id] = l
		}
	}
	return out, nil
}

func (s *memStore) FoundryLoadHoldings(_ context.Context, _, loadID string) (access.Holdings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.holdings[loadID], nil
}

func (s *memStore) SetFoundryQuestionSeen(_ context.Context, questionID string, seen *access.Inputs, items []access.ItemRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen, s.seenItems = map[string]*access.Inputs{}, map[string][]access.ItemRef{}
	}
	s.seen[questionID], s.seenItems[questionID] = seen, items
	return nil
}

func (s *memStore) ListFoundryLoadInputs(_ context.Context, _ string, loadIDs []string) (map[string]model.FoundryLoadInputs, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]model.FoundryLoadInputs{}
	for _, l := range s.currentLoads {
		if slices.Contains(loadIDs, l.LoadID) {
			out[l.LoadID] = l
		}
	}
	for id, l := range s.olderLoads {
		if slices.Contains(loadIDs, id) {
			out[id] = l
		}
	}
	return out, nil
}

func (s *memStore) FoundryTeamsOf(_ context.Context, _, userID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.teams[userID], nil
}

// ListFoundryQuestionHistory answers a slice of its own, as the store does:
// the runner drops turns from what it is given.
func (s *memStore) ListFoundryQuestionHistory(context.Context, *model.FoundryQuestion, int) ([]*model.FoundryQuestion, error) {
	return slices.Clone(s.history), nil
}

// ListFoundryQuestionThreadScopes answers a slice of its own too.
func (s *memStore) ListFoundryQuestionThreadScopes(context.Context, *model.FoundryQuestion, int) ([]model.ThreadScopeRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.threadScopeReads++
	return slices.Clone(s.threadScopes), s.threadScopeErr
}

func (s *memStore) AppendFoundryQuestionEvents(_ context.Context, _, workerID string, events []json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelled || workerID != "w1" {
		return foundrystore.ErrNotFound
	}
	if s.appendErr != nil {
		err := s.appendErr
		s.appendErr = nil
		return err
	}
	s.events = append(s.events, events...)
	s.log = append(s.log, "append")
	s.appends++
	if s.appends == s.cancelAfter {
		s.cancelled = true
	}
	return nil
}

func (s *memStore) ReleaseFoundryQuestionReservation(_ context.Context, _, workerID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.cancelled || workerID != "w1":
		return foundrystore.ErrNotFound
	case s.releaseErr != nil:
		return s.releaseErr
	}
	s.releases++
	s.log = append(s.log, "release")
	return nil
}

func (s *memStore) AcquireLoadBoost(_ context.Context, _ string, b model.FoundryLoadBoost) (ports.BoostChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acquireErr != nil {
		return ports.BoostChange{}, s.acquireErr
	}
	s.acquired = append(s.acquired, b)
	s.log = append(s.log, "boost")
	return ports.BoostChange{ClusterID: "shared", Revision: 7}, nil
}

func (s *memStore) ReleaseLoadBoost(_ context.Context, b model.FoundryLoadBoost) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, b)
	s.log = append(s.log, "unboost")
	return nil
}

func (s *memStore) SyncedRevision(context.Context, string) (uint64, error) {
	return 0, errors.New("a question does not wait for the sync")
}

func (s *memStore) ClaimFoundryQuestion(_ context.Context, workerID string, claim model.FoundryQuestionClaim) (*model.FoundryQuestion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if workerID != "w1" || claim.Limits.CapMicros != 30_000_000 || claim.Limits.Running != 4 || claim.Defer <= 0 {
		return nil, fmt.Errorf("unexpected claim %+v", claim)
	}
	if len(s.claims) == 0 {
		return nil, nil
	}
	q := s.claims[0]
	s.claims = s.claims[1:]
	return q, nil
}

func (s *memStore) RenewFoundryQuestionLease(context.Context, string, string, time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renews++
	if s.cancelled {
		return foundrystore.ErrNotFound
	}
	return nil
}

func (s *memStore) SettleFoundryQuestion(_ context.Context, _, _ string, outcome model.FoundryQuestionOutcome) error {
	if err := outcome.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelled {
		return foundrystore.ErrNotFound
	}
	s.settled = append(s.settled, outcome)
	s.log = append(s.log, "settle")
	return nil
}

func (s *memStore) SweepLoadBoosts(context.Context, int) (int, error) { return 0, nil }

// gateway answers every query and records each body.
type gateway struct {
	store  *memStore
	mu     sync.Mutex
	bodies []string
}

func (g *gateway) Query(_ context.Context, _, tenantID string, body []byte, _ http.Header) (helixgateway.Response, error) {
	g.store.record("read")
	g.mu.Lock()
	defer g.mu.Unlock()
	g.bodies = append(g.bodies, tenantID+" "+string(body))
	return helixgateway.Response{StatusCode: 200, ContentType: "application/json", Body: []byte(`{"rows":[]}`)}, nil
}

type harness struct {
	task    *Task
	store   *memStore
	agent   *fakeAgent
	gateway *gateway
	ai      *ai.Resolver
	ledger  *allowancetest.Ledger
}

// houseKey is Helix's Claude's key in the tests.
const houseKey = "sk-ant-api03-house-sentinel-0123456789"

func newHarness(t *testing.T) *harness {
	t.Helper()
	cfg := config.Defaults()
	cfg.Foundry.Graph.LoadRateLimit = config.GraphLoadRateLimit{RequestsPerSecond: 50, Burst: 100}
	cfg.Foundry.AI.Default = config.AIDefault{Provider: "anthropic", APIKey: houseKey, Models: config.AIModels{
		Draft: "claude-opus-5-5", Ask: "claude-sonnet-5-5", Extract: "claude-haiku-5-5", Verify: "claude-sonnet-5-5",
	}}
	// Raised since the questions were asked, with $0.50 each: a question keeps its own cap.
	cfg.Foundry.Ask.MaxUSD = 1
	gen, goal := "gen-1", "Track who signs our contracts"
	def, _ := json.Marshal(engine.Definition{
		Format: "agent_bundle", Status: engine.StatusDone, OntologyTOML: "version = \"draft\"\n", MappingsTOML: "ontology = \"draft\"\n",
		Draft: json.RawMessage(`{"items":{"type.Customer":{}}}`), Questions: json.RawMessage(`[{"id":"q1"}]`),
	})
	store := &memStore{
		ontology: &model.FoundryOntology{ID: "ont-1", WorkspaceID: "ws-1", TenantID: "tenant-1", ProjectID: "proj-1"},
		tenant:   &ports.Database{TenantID: "tenant-1", WorkspaceID: "ws-1", ProjectID: "proj-1"},
		load:     &model.FoundryLoad{ID: "load-1", OntologyID: "ont-1", VersionID: "ver-3", Version: 3, MarkerVersion: 3, Status: model.FoundryLoadReady},
		// The catalog names the sets of the load's version's scope, which
		// may be more than its generation picked (a revision's routes).
		version: &model.OntologyVersion{
			ID: "ver-3", OntologyID: "ont-1", Version: 3, Format: model.OntologyFormatAgentBundle, GenerationID: &gen, Definition: def,
			DocumentSetIDs: &[]string{"set-1", "set-notes", "set-gone"},
		},
		generation: &model.OntologyGeneration{ID: gen, OntologyID: "ont-1", Goal: &goal, Input: model.OntologyGenerationInput{
			Tables:         []model.OntologyGenerationTable{{ConnectorID: "conn-1", Table: "customers"}, {ConnectorID: "conn-crm", Table: "deals"}},
			DocumentSetIDs: []string{"set-1"},
			Documents:      []model.OntologyGenerationDocument{{ID: "doc-csv", SetID: "set-1"}, {ID: "doc-gone", SetID: "set-1"}},
		}},
		history: []*model.FoundryQuestion{{Question: "Who are our customers?", Result: json.RawMessage(answeredResult)}},
	}
	agent := &fakeAgent{info: &agentv1.GetInfoResponse{ContractVersion: engine.ContractVersion, Providers: []string{"anthropic"}},
		ask: answer(answeredResult)}
	resolver, err := ai.NewResolver(&cfg, store, onPro{})
	if err != nil {
		t.Fatal(err)
	}
	ledger := &allowancetest.Ledger{}
	g := &gateway{store: store}
	proxy, err := graphproxy.ServeReadOnly(g, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	task := &Task{deps: Deps{Cfg: &cfg},
		cfg: cfg.Foundry.Ask, queue: store, boosts: store, workerID: "w1", closeFn: func() error { return nil }, slots: make(chan struct{}, cfg.Foundry.Ask.Concurrency),
		now: func() time.Time { return time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC) },
		runner: &runner{db: store, dbs: store, people: emails{}, boosts: store, agent: startAgent(t, agent), ai: resolver, meter: ledger.Meter(), cfg: &cfg, workerID: "w1", proxy: proxy,
			flushEvery: 5 * time.Millisecond},
	}
	return &harness{task: task, store: store, agent: agent, gateway: g, ai: resolver, ledger: ledger}
}

// question is attempt n of a question of load-1, asked at noon.
func question(attempt int) *model.FoundryQuestion {
	return &model.FoundryQuestion{
		ID: "q-2", WorkspaceID: "ws-1", OntologyID: "ont-1", LoadID: "load-1", VersionID: "ver-3", ThreadID: "q-1",
		Question: "Which customers signed this year?", Focus: json.RawMessage(`{"type":"Customer","id":"scus_1"}`), Status: model.FoundryQuestionRunning,
		Attempts: attempt, MaxUSDMicros: 500_000, CreatedAt: time.Date(2026, 10, 19, 11, 59, 0, 0, time.UTC),
	}
}

const (
	answeredResult = `{"status":"answered","answer":{"blocks":[{"para":"Acme signed [c1]."},{"list":["Globex [c2]"]}]},` +
		`"citations":[{"marker":"c1","evidence_id":"e1","target":{"entity":{"type":"Customer","id":"acme"}}},` +
		`{"marker":"c2","evidence_id":"e1","target":{"result":{"evidence_id":"e1"}}}],"queries":[],` +
		`"usage":{"input":1000,"cache_read":200,"cache_write":300,"output":400,"usd":0.031}}`
	cannotResult = `{"status":"cannot_answer","reason":"No link says who signed.","gap":"A signed_by link.","kind":"undeclared_relation","queries":[],` +
		`"usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":0.002}}`
	budgetResult = `{"status":"budget_exhausted","limit":"steps","queries":[],"usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":0.5}}`
)

// budgetResultOf is a question the cap limit ended; an empty limit leaves it
// out, as a result of a contract before 4.41.0 did.
func budgetResultOf(limit engine.AskLimit) string {
	if limit == engine.AskLimitUnnamed {
		return `{"status":"budget_exhausted","queries":[],"usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":0.5}}`
	}
	return strings.Replace(budgetResult, `"limit":"steps"`, `"limit":"`+string(limit)+`"`, 1)
}

// failedResult is a question that failed for reason.
func failedResult(reason engine.AskFailure) string {
	return `{"status":"failed","reason":"` + string(reason) + `","queries":[],"usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":0.004}}`
}

// askEvents are a question's events: a read recorded as evidence, a call the
// agent refused, and the answer that ended the question, which has neither.
var askEvents = []string{
	`{"event":"started","model":"claude-sonnet-5-5","provider":"anthropic"}`,
	`{"event":"tool_call","call_id":"c1","tool":"query","input":{"query":{"start":{"type":"Customer"}}}}`,
	`{"event":"tool_result","call_id":"c1","evidence_id":"e1","summary":"2 rows"}`,
	`{"event":"tool_call","call_id":"c2","tool":"find_entities","input":{"type":"Planet","by":"name","value":"Mars"}}`,
	"{\"event\":\"tool_result\",\"call_id\":\"c2\",\"summary\":\"find_entities\",\"error\":\"no type `Planet`\"}",
	`{"event":"tool_call","call_id":"c3","tool":"answer","input":{"blocks":[{"para":"Acme signed [c1]."}]}}`,
	`{"event":"tool_result","call_id":"c3","summary":"answer: ended the question"}`,
	`{"event":"finished"}`,
}

// spentEvents are what the agent says it spent after each of two model
// calls, $0.012 in all.
var spentEvents = []string{
	`{"event":"spent","usage":{"input":400,"cache_read":100,"cache_write":0,"output":20,"usd":0.005}}`,
	`{"event":"spent","usage":{"input":900,"cache_read":200,"cache_write":0,"output":50,"usd":0.012}}`,
}

// decodeAsk reads a request the agent got, and its models block as sent: the
// worker writes models, never reads them.
func decodeAsk(t *testing.T, raw string) (engine.AskRequest, json.RawMessage) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	models := fields["models"]
	// The scope is an interface, which askedScope reads.
	delete(fields, "models")
	delete(fields, "scope")
	rest, _ := json.Marshal(fields)
	var req engine.AskRequest
	if err := json.Unmarshal(rest, &req); err != nil {
		t.Fatal(err)
	}
	return req, models
}

// helixTarget is the proxy an AskRequest's agent reads through.
func helixTarget(request string) (engine.HelixTarget, error) {
	var req struct {
		Helix engine.HelixTarget `json:"helix"`
	}
	err := json.Unmarshal([]byte(request), &req)
	return req.Helix, err
}

// postQuery sends body to target's proxy with token and headers, as the
// agent does, and returns the status.
func postQuery(target engine.HelixTarget, token, body string, headers map[string]string) (int, error) {
	httpReq, err := http.NewRequest(http.MethodPost, target.URL+graphproxy.QueryPath, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+token)
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

// readThroughProxy reads once through the request's proxy, then tries a
// write, which the proxy must refuse.
func readThroughProxy(request string) error {
	target, err := helixTarget(request)
	if err != nil {
		return err
	}
	if code, err := postQuery(target, target.Token, `{"request_type":"read","query":{}}`, nil); err != nil || code != http.StatusOK {
		return fmt.Errorf("read: %d %v", code, err)
	}
	if code, err := postQuery(target, target.Token, `{"request_type":"write","query":{}}`, nil); err != nil || code != http.StatusForbidden {
		return fmt.Errorf("write: %d %v", code, err)
	}
	return nil
}

// answer reads through the proxy, sends askEvents one at a time, then result.
func answer(result string) func(string, agentv1.Agent_AskServer) error {
	return func(req string, stream agentv1.Agent_AskServer) error {
		if err := readThroughProxy(req); err != nil {
			return status.Error(codes.Internal, err.Error())
		}
		for _, e := range askEvents {
			if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: e}}); err != nil {
				return err
			}
			time.Sleep(10 * time.Millisecond)
		}
		return stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_ResultJson{ResultJson: result}})
	}
}

// stoppedAfter is an agent that sends the first n of askEvents, and with any
// spentEvents, waits until the worker stored the first, then has the worker stop (stop cancels the
// context process runs under) and ends as a cancelled call does.
func stoppedAfter(h *harness, stop func(), n int) func(string, agentv1.Agent_AskServer) error {
	return func(_ string, stream agentv1.Agent_AskServer) error {
		sent := slices.Clone(askEvents[:n])
		if n > 0 {
			sent = slices.Concat(spentEvents, sent)
		}
		for _, e := range sent {
			if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: e}}); err != nil {
				return err
			}
		}
		for stored := 0; stored < n; {
			select {
			case <-stream.Context().Done():
				return stream.Context().Err()
			case <-time.After(time.Millisecond):
			}
			h.store.mu.Lock()
			stored = len(h.store.events)
			h.store.mu.Unlock()
		}
		stop()
		<-stream.Context().Done()
		return stream.Context().Err()
	}
}

func (h *harness) run(t *testing.T, q *model.FoundryQuestion) []model.FoundryQuestionOutcome {
	t.Helper()
	h.task.process(context.Background(), q)
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	return append([]model.FoundryQuestionOutcome(nil), h.store.settled...)
}

func TestAnswer(t *testing.T) {
	// The agent gets the version's definition, the generation's goal and
	// tables, the thread's earlier answers and the question's caps, and reads
	// through a read-only proxy to the ontology's tenant, at the boosted
	// limit; every event is stored, in order, before the result settles the
	// question with what it spent.
	t.Run("answers through a read-only proxy and settles the result", func(t *testing.T) {
		h := newHarness(t)
		settled := h.run(t, question(1))
		if len(settled) != 1 {
			t.Fatalf("settled %+v", settled)
		}
		got := settled[0]
		if got.Status != model.FoundryQuestionAnswered || got.RetryAt != nil || string(got.Result) != answeredResult || got.Error != "" {
			t.Fatalf("outcome = %+v", got)
		}
		if got.Spend != (model.FoundryGraphJobSpend{USDMicros: 31_000, InputTokens: 1500, OutputTokens: 400}) {
			t.Fatalf("spend = %+v", got.Spend)
		}
		if len(h.store.events) != len(askEvents) {
			t.Fatalf("stored %d events", len(h.store.events))
		}
		for i, e := range h.store.events {
			if string(e) != askEvents[i] {
				t.Fatalf("event %d = %s", i, e)
			}
		}
		log := strings.Join(h.store.log, ",")
		if !strings.HasPrefix(log, "boost,read,") || !strings.HasSuffix(log, "unboost,settle") || strings.Contains(log, "settle,append") {
			t.Fatalf("log = %s", log)
		}
		want := model.FoundryLoadBoost{TenantID: "tenant-1", Holder: model.FoundryBoostQuestion, JobID: "q-2", Attempt: 1,
			RequestsPerSecond: 50, Burst: 100, TTL: h.task.cfg.AttemptTimeout() + boost.Margin}
		if len(h.store.acquired) != 1 || h.store.acquired[0] != want || len(h.store.released) != 1 || h.store.released[0] != want {
			t.Fatalf("acquired %+v, released %+v", h.store.acquired, h.store.released)
		}
		if len(h.gateway.bodies) != 1 || h.gateway.bodies[0] != `tenant-1 {"query":{},"request_type":"read"}` {
			t.Fatalf("the gateway saw %v", h.gateway.bodies)
		}

		if err := contracttest.Validate(t, contracttest.Schema(t, "ask_request.json"), []byte(h.agent.calls()[0])); err != nil {
			t.Fatalf("the request does not match ask_request.json: %v", err)
		}
		req, models := decodeAsk(t, h.agent.calls()[0])
		// It runs on Helix's Claude, whose key goes in the call's metadata alone.
		const house = `{"endpoint":{"provider":"anthropic","call_timeout_secs":600},"ask":{"name":"claude-sonnet-5-5","price":"table","reasoning":true}}`
		if string(models) != house || len(h.agent.keys) != 1 || fmt.Sprint(h.agent.keys[0]) != "["+houseKey+"]" ||
			strings.Contains(h.agent.calls()[0], houseKey) {
			t.Fatalf("models %s, keys %v", models, h.agent.keys)
		}
		catalog := []engine.CatalogEntry{
			{ID: engine.TableSourceID("conn-1", "customers"), Kind: engine.CatalogTable, Name: "Stripe / customers"},
			{ID: engine.TableSourceID("conn-crm", "deals"), Kind: engine.CatalogTable, Name: "conn-crm / deals"},
			{ID: "doc-csv", Kind: engine.CatalogTable, Name: "Contracts / orders.csv"},
			{ID: "doc-gone", Kind: engine.CatalogTable, Name: "doc-gone"},
			{ID: "set-1", Kind: engine.CatalogDocumentSet, Name: "Contracts"},
			// A connector's set is named as its connection's tables are.
			{ID: "set-notes", Kind: engine.CatalogDocumentSet, Name: "Team Granola / Notes"},
			{ID: "set-gone", Kind: engine.CatalogDocumentSet, Name: "set-gone"},
		}
		switch {
		case req.RequestID != "q-2" || req.Database != "tenant-1" || req.Load != "load-1" || req.OntologyVersion != "foundry-v3":
			t.Fatalf("ids = %+v", req)
		case req.OntologyTOML != "version = \"draft\"\n" || req.MappingsTOML != "ontology = \"draft\"\n" ||
			req.DraftJSON != `{"items":{"type.Customer":{}}}` || req.QuestionsJSON != `[{"id":"q1"}]`:
			t.Fatalf("definition = %+v", req)
		case req.Goal != "Track who signs our contracts" || fmt.Sprint(req.Catalog) != fmt.Sprint(catalog):
			t.Fatalf("goal %q, catalog %+v", req.Goal, req.Catalog)
		case req.Question != "Which customers signed this year?" || req.Focus == nil ||
			req.Focus.Type != "Customer" || req.Focus.ID != "scus_1" || req.Focus.Key != nil || req.AskedAt != "2026-10-19T11:59:00Z":
			t.Fatalf("question = %+v", req)
		case len(req.History) != 1 || req.History[0] != (engine.AskTurn{Question: "Who are our customers?", Answer: "Acme signed [c1].\n\n- Globex [c2]"}):
			t.Fatalf("history = %+v", req.History)
		case req.Limits != (engine.AskLimits{MaxUSD: 0.5, MaxSteps: 20, MaxWallSecs: 240, MaxReads: 12, Read: engine.AskReadLimits{WallMS: 5000, ScanEntities: 20000}}):
			t.Fatalf("limits = %+v", req.Limits)
		case !strings.HasPrefix(req.Helix.URL, "http://127.0.0.1:") || req.Helix.Token == "" || req.Helix.TimeoutSecs != 30:
			t.Fatalf("helix = %+v", req.Helix)
		}
	})

	// A question asked as of a day sends it as valid_at beside when it was
	// asked (contract 4.28.0), in a request the agent accepts; one asked as of
	// now sends no valid_at.
	t.Run("asks as of the question's day", func(t *testing.T) {
		h := newHarness(t)
		q := question(1)
		day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		q.ValidAt = &day
		if settled := h.run(t, q); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		body := h.agent.calls()[0]
		if err := contracttest.Validate(t, contracttest.Schema(t, "ask_request.json"), []byte(body)); err != nil {
			t.Fatalf("the request does not match ask_request.json: %v", err)
		}
		req, _ := decodeAsk(t, body)
		if req.AskedAt != "2026-10-19T11:59:00Z" || req.ValidAt != "2026-03-01" {
			t.Fatalf("asked_at %q, valid_at %q", req.AskedAt, req.ValidAt)
		}
		// Accepted as of a day the API's clock reached before the database's
		// created_at did, it is asked no earlier than that day.
		ahead := newHarness(t)
		early := question(1)
		next := early.CreatedAt.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
		early.ValidAt = &next
		ahead.run(t, early)
		req, _ = decodeAsk(t, ahead.agent.calls()[0])
		if req.AskedAt != next.Format(time.RFC3339) || req.ValidAt != next.Format(time.DateOnly) {
			t.Fatalf("asked_at %q, valid_at %q", req.AskedAt, req.ValidAt)
		}
		plain := newHarness(t)
		plain.run(t, question(1))
		if body := plain.agent.calls()[0]; strings.Contains(body, "valid_at") || !strings.Contains(body, `"asked_at":"2026-10-19T11:59:00Z"`) {
			t.Fatalf("a question as of now sent %s", body)
		}
	})

	// The agent stops itself at its wall-time cap; the attempt's own bound,
	// which the call carries, also allows for the wait on a sidecar still
	// starting, so the call has AskAttemptMargin past the cap however long
	// the sidecar took, and an agent at its cap is never cut off first.
	t.Run("gives the agent its wall-time cap and the margin", func(t *testing.T) {
		for _, delay := range []time.Duration{0, 500 * time.Millisecond} {
			h := newHarness(t)
			h.agent.infoDelay = delay
			left := make(chan time.Duration, 1)
			h.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
				deadline, ok := stream.Context().Deadline()
				if !ok {
					return status.Error(codes.Internal, "the call has no deadline")
				}
				left <- time.Until(deadline)
				return answer(answeredResult)(req, stream)
			}
			if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
				t.Fatalf("info after %s: settled %+v", delay, settled)
			}
			want, bound := time.Duration(h.task.cfg.MaxWallSecs)*time.Second+config.AskAttemptMargin, h.task.cfg.AttemptTimeout()
			if got := <-left; got < want || got > bound {
				t.Fatalf("info after %s: the agent's call had %s left, want at least %s and at most %s", delay, got, want, bound)
			}
		}
	})

	// Each read of the question runs under the deployment's caps, not the
	// agent's own: a local install raises them for reads over a month of
	// rows, and a question set past them reads within them all the same.
	t.Run("sends the configured caps of each read", func(t *testing.T) {
		h := newHarness(t)
		h.task.runner.cfg.Foundry.Ask.ReadWallMS, h.task.runner.cfg.Foundry.Ask.ReadScanEntities = 30_000, 100_000
		if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		raw := h.agent.calls()[0]
		if err := contracttest.Validate(t, contracttest.Schema(t, "ask_request.json"), []byte(raw)); err != nil {
			t.Fatalf("the request does not match ask_request.json: %v", err)
		}
		if req, _ := decodeAsk(t, raw); req.Limits.Read != (engine.AskReadLimits{WallMS: 30_000, ScanEntities: 100_000}) {
			t.Fatalf("read caps = %+v", req.Limits.Read)
		}
	})

	// The pod's one read-only proxy serves every question: a question's token
	// reaches its database only while its attempt runs, so nothing the agent
	// sends once the attempt is over (or the boost released) is read.
	t.Run("ends the question's token with its attempt", func(t *testing.T) {
		h := newHarness(t)
		if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		target, err := helixTarget(h.agent.calls()[0])
		if err != nil {
			t.Fatal(err)
		}
		code, err := postQuery(target, target.Token, `{"request_type":"read","query":{}}`, nil)
		if err != nil || code != http.StatusUnauthorized || len(h.gateway.bodies) != 1 {
			t.Fatalf("a read after the attempt: status %d (%v), the gateway saw %v", code, err, h.gateway.bodies)
		}
	})

	// The fake agent's events and results are ones the agent sends.
	t.Run("speaks the vendored contract", func(t *testing.T) {
		events, results := contracttest.Schema(t, "ask_event.json"), contracttest.Schema(t, "ask_result.json")
		for _, e := range askEvents {
			if err := contracttest.Validate(t, events, []byte(e)); err != nil {
				t.Errorf("event %s: %v", e, err)
			}
		}
		for _, r := range []string{answeredResult, cannotResult, budgetResult, failedResult(engine.AskNoAnswer)} {
			if err := contracttest.Validate(t, results, []byte(r)); err != nil {
				t.Errorf("result %s: %v", r, err)
			}
		}
	})

	// A question that failed says why, in the user's words, for each reason
	// the agent gives; it keeps the result and is charged what it spent.
	t.Run("words each failure's reason", func(t *testing.T) {
		for reason, want := range map[engine.AskFailure]string{
			engine.AskModelFailed: "provider is busy", engine.AskModelRefused: "declined",
			engine.AskModelTimeout: "provider stopped responding", engine.AskNoAnswer: "without an answer",
			engine.AskLoadUnknown: "no longer in the database", engine.AskLoadMismatch: "another version",
			engine.AskStoreFailed: "graph could not be read",
		} {
			h := newHarness(t)
			h.agent.ask = answer(failedResult(reason))
			settled := h.run(t, question(1))
			if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || settled[0].RetryAt != nil ||
				!strings.Contains(settled[0].Error, want) || string(settled[0].Result) != failedResult(reason) || settled[0].Spend.USDMicros != 4_000 {
				t.Fatalf("%s: settled %+v", reason, settled)
			}
		}
	})

	// A question that can't be answered keeps the agent's reason and gap
	// for the website; one that ran out of its caps fails, keeping what it found.
	t.Run("settles cannot_answer and a budget stop", func(t *testing.T) {
		for result, want := range map[string]model.FoundryQuestionStatus{
			cannotResult: model.FoundryQuestionCannotAnswer, budgetResult: model.FoundryQuestionFailed,
		} {
			h := newHarness(t)
			h.agent.ask = answer(result)
			settled := h.run(t, question(1))
			if len(settled) != 1 || settled[0].Status != want || string(settled[0].Result) != result {
				t.Fatalf("%s: settled %+v", result, settled)
			}
		}
	})

	// A budget stop says which cap ended it, with its steps or seconds as the
	// request sent it; one that names none lists them all. A wall-time stop
	// also says the model or the database may have been slow.
	t.Run("words a budget stop by its limit", func(t *testing.T) {
		for limit, want := range map[engine.AskLimit]string{
			engine.AskLimitSpend:    "the question reached its spending limit before an answer; ask something narrower",
			engine.AskLimitSteps:    "the question used its 20 steps before an answer; ask something narrower",
			engine.AskLimitWallTime: "the question ran past its 240-second limit before an answer; the model or the database may have been slow, so ask again or ask something narrower",
			engine.AskLimitContext:  "the question grew too long for the model's context window before an answer; ask something narrower",
			engine.AskLimitUnnamed:  "the question reached its spending limit, or its limit of 20 steps or 240 seconds, before an answer; ask something narrower",
		} {
			h := newHarness(t)
			result := budgetResultOf(limit)
			h.agent.ask = answer(result)
			settled := h.run(t, question(1))
			if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || settled[0].RetryAt != nil ||
				string(settled[0].Result) != result || settled[0].Error != want || settled[0].Spend.USDMicros != 500_000 {
				t.Fatalf("%q: settled %+v", limit, settled)
			}
		}
	})

	// A question of a split version records where it read (contract
	// 4.48.0); the result is stored as sent, its scope with it, and one whose
	// scope the backend can't read is answered all the same.
	t.Run("keeps a result's scope, and its answer when the scope can't be read", func(t *testing.T) {
		schema := contracttest.Schema(t, "ask_result.json")
		for scope, readable := range map[string]bool{
			`{"mode":"route","opened":[{"subgraph":"core","by":"base"}],"unopened":["hr"],"ignored":[]}`: true,
			`{"mode":"only","opened":[{"subgraph":"core","by":"widen"}],"unopened":[]}`:                  false,
		} {
			result := strings.Replace(answeredResult, `"queries":[]`, `"queries":[],"scope":`+scope, 1)
			if err := contracttest.Validate(t, schema, []byte(result)); (err == nil) != readable {
				t.Fatalf("%s: %v", scope, err)
			}
			h := newHarness(t)
			h.agent.ask = answer(result)
			settled := h.run(t, question(1))
			if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered || string(settled[0].Result) != result {
				t.Fatalf("%s: settled %+v", scope, settled)
			}
		}
	})

	// A question with no thread history and a version with no generation
	// and no set still asks, with empty arrays where the schema needs them.
	t.Run("asks without history or a generation", func(t *testing.T) {
		h := newHarness(t)
		h.store.history, h.store.version.GenerationID, h.store.version.DocumentSetIDs = nil, nil, &[]string{}
		if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		raw := h.agent.calls()[0]
		if !strings.Contains(raw, `"history":[]`) || !strings.Contains(raw, `"catalog":[]`) || !strings.Contains(raw, `"goal":""`) {
			t.Fatalf("request = %s", raw)
		}
	})
}

// A question of a load set-current moved in place names the load by the
// label its graph records, not by the version the load is read at, whose
// definition it still sends, and whose subgraphs its scope reads.
func TestAnswerOfALoadMovedInPlace(t *testing.T) {
	h := newHarness(t)
	h.store.load.MarkerVersion = 2
	if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
		t.Fatalf("settled %+v", settled)
	}
	req, _ := decodeAsk(t, h.agent.calls()[0])
	if req.Load != "load-1" || req.OntologyVersion != "foundry-v2" || req.OntologyTOML != "version = \"draft\"\n" {
		t.Fatalf("asked load %s as %s with %q: want its marker's foundry-v2 and the definition of the version it is read at",
			req.Load, req.OntologyVersion, req.OntologyTOML)
	}
	if got := askedScope(t, h); got != "" {
		t.Fatalf("a whole version's question was sent scope %s", got)
	}

	// Split in place: the load keeps its marker, and ver-3, the version it is
	// read at, has dropped `usage`, which the thread's pick named, so the
	// pick becomes where a route starts.
	t.Run("split in place, after a pick the split dropped", func(t *testing.T) {
		h := splitHarness(t)
		h.store.load.MarkerVersion = 2
		h.store.version.Subgraphs = []model.OntologyVersionSubgraph{{Name: "billing"}, {Name: "core"}}
		usage, err := model.NewScopePick([]string{"billing", "usage"})
		if err != nil {
			t.Fatal(err)
		}
		h.store.threadScopes = []model.ThreadScopeRow{{ID: "q-1", LoadID: "load-1", Scope: usage}}
		if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		req, _ := decodeAsk(t, h.agent.calls()[0])
		if req.OntologyVersion != "foundry-v2" {
			t.Fatalf("asked as %s, want the marker's foundry-v2", req.OntologyVersion)
		}
		if got := askedScope(t, h); got != `{"route":{"start":["billing"]}}` {
			t.Fatalf("scope %s, want a route from what the split kept", got)
		}
	})
}

// A load whose reload folded its marker and stopped before its move was
// dropped: the agent finds it under the version it is read at, the store
// puts its row right, and the question is asked once more by that label.
func TestAnswerAfterALostFold(t *testing.T) {
	mismatch := failedResult(engine.AskLoadMismatch)
	// asks answers each call with the next of results.
	asks := func(results ...string) func(string, agentv1.Agent_AskServer) error {
		n := 0
		return func(req string, stream agentv1.Agent_AskServer) error {
			n++
			return answer(results[min(n, len(results))-1])(req, stream)
		}
	}
	t.Run("asks again once the store put the load right", func(t *testing.T) {
		h := newHarness(t)
		h.store.load.MarkerVersion = 2
		h.store.reconciles = map[string]bool{"foundry-v3": true}
		h.agent.ask = asks(mismatch, answeredResult)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered || string(settled[0].Result) != answeredResult {
			t.Fatalf("settled %+v", settled)
		}
		// Charged both: what the first spent, and the second's answer.
		if got := settled[0].Spend; got.USDMicros != 4_000+31_000 || got.InputTokens != 10+1500 || got.OutputTokens != 5+400 {
			t.Fatalf("spend %+v", got)
		}
		calls := h.agent.calls()
		if len(calls) != 2 {
			t.Fatalf("%d asks", len(calls))
		}
		first, _ := decodeAsk(t, calls[0])
		second, _ := decodeAsk(t, calls[1])
		if first.OntologyVersion != "foundry-v2" || second.OntologyVersion != "foundry-v3" || second.RequestID != first.RequestID {
			t.Fatalf("asked as %s, then %s", first.OntologyVersion, second.OntologyVersion)
		}
		if got := second.Limits.MaxUSD; got < 0.4959 || got > 0.4961 {
			t.Fatalf("the second ask's cap is $%v: want what the first left of $0.50", second.Limits.MaxUSD)
		}
		if !slices.Equal(h.store.reconciled, []string{"foundry-v3"}) {
			t.Fatalf("reconciled %v", h.store.reconciled)
		}
	})
	t.Run("fails on a second mismatch", func(t *testing.T) {
		h := newHarness(t)
		h.store.load.MarkerVersion = 2
		h.store.reconciles = map[string]bool{"foundry-v3": true}
		h.agent.ask = asks(mismatch)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || settled[0].RetryAt != nil ||
			!strings.Contains(settled[0].Error, "another version") || settled[0].Spend.USDMicros != 8_000 {
			t.Fatalf("settled %+v", settled)
		}
		if calls := h.agent.calls(); len(calls) != 2 {
			t.Fatalf("%d asks, want one more and no further", len(calls))
		}
	})
	t.Run("asks again once a remap whose record was lost is put right", func(t *testing.T) {
		// The remap moved the marker from v3 to v5 and its job crashed before
		// recording it: the row names v3, with no move of its own.
		h := newHarness(t)
		h.store.remaps = []string{"foundry-v5"}
		h.store.reconciles = map[string]bool{"foundry-v5": true}
		h.agent.ask = asks(mismatch, answeredResult)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		calls := h.agent.calls()
		if len(calls) != 2 {
			t.Fatalf("%d asks", len(calls))
		}
		first, _ := decodeAsk(t, calls[0])
		second, _ := decodeAsk(t, calls[1])
		if first.OntologyVersion != "foundry-v3" || second.OntologyVersion != "foundry-v5" {
			t.Fatalf("asked as %s, then %s", first.OntologyVersion, second.OntologyVersion)
		}
		if !slices.Equal(h.store.reconciled, []string{"foundry-v5"}) {
			t.Fatalf("reconciled %v", h.store.reconciled)
		}
	})
	t.Run("asks again by the label the load moved to meanwhile", func(t *testing.T) {
		// A fold or remap moved the load, and recorded it, after the request
		// was built: nothing is left to put right.
		h := newHarness(t)
		first := asks(mismatch)
		calls := 0
		h.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
			calls++
			if calls == 1 {
				h.store.mu.Lock()
				h.store.load.Version, h.store.load.MarkerVersion = 4, 4
				h.store.mu.Unlock()
				return first(req, stream)
			}
			return answer(answeredResult)(req, stream)
		}
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		asked := h.agent.calls()
		second, _ := decodeAsk(t, asked[len(asked)-1])
		if len(asked) != 2 || second.OntologyVersion != "foundry-v4" {
			t.Fatalf("%d asks, the last as %s", len(asked), second.OntologyVersion)
		}
		if len(h.store.reconciled) != 0 {
			t.Fatalf("reconciled %v: the row had moved already", h.store.reconciled)
		}
	})
	t.Run("a remap the store doesn't record is not asked again", func(t *testing.T) {
		h := newHarness(t)
		h.store.remaps = []string{"foundry-v5"}
		h.agent.ask = asks(mismatch, answeredResult)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || len(h.agent.calls()) != 1 {
			t.Fatalf("settled %+v after %d asks", settled, len(h.agent.calls()))
		}
		if !slices.Equal(h.store.reconciled, []string{"foundry-v5"}) {
			t.Fatalf("reconciled %v", h.store.reconciled)
		}
	})
	t.Run("a fill's marker ahead of its row after a failed remap moves nothing", func(t *testing.T) {
		// A remap from v3 to v5 ended not_confined, its marker never moved; a
		// fill from v3 then moved the marker ahead of the row, which still
		// names v3. The store would follow the remap's version if asked, so
		// with the fill beside it the worker gets no guess to hand it.
		h := newHarness(t)
		h.store.remaps, h.store.filling = []string{"foundry-v5"}, true
		h.store.reconciles = map[string]bool{"foundry-v5": true}
		h.agent.ask = asks(mismatch, answeredResult)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || !strings.Contains(settled[0].Error, "another version") {
			t.Fatalf("settled %+v", settled)
		}
		if calls := h.agent.calls(); len(calls) != 1 {
			t.Fatalf("%d asks, want the mismatch's failure as it is", len(calls))
		}
		if len(h.store.reconciled) != 0 || h.store.load.Version != 3 {
			t.Fatalf("reconciled %v, the row at v%d: want it left at v3", h.store.reconciled, h.store.load.Version)
		}
	})
	t.Run("a failed read of the load's reloads is retried", func(t *testing.T) {
		h := newHarness(t)
		h.store.remapErr = errors.New("db blip")
		h.agent.ask = asks(mismatch, answeredResult)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].RetryAt == nil {
			t.Fatalf("settled %+v", settled)
		}
	})
	for name, setup := range map[string]func(h *harness){
		"a load whose row and marker agree": func(*harness) {},
		"a move the store doesn't record":   func(h *harness) { h.store.load.MarkerVersion = 2 },
	} {
		t.Run(name+" is not asked again", func(t *testing.T) {
			h := newHarness(t)
			setup(h)
			h.agent.ask = asks(mismatch, answeredResult)
			settled := h.run(t, question(1))
			if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || !strings.Contains(settled[0].Error, "another version") {
				t.Fatalf("settled %+v", settled)
			}
			if calls := h.agent.calls(); len(calls) != 1 {
				t.Fatalf("%d asks", len(calls))
			}
		})
	}
}

func TestSharedReadProxy(t *testing.T) {
	// The pod's questions share its one read-only proxy, each with a token of
	// its own: a question's reads reach only its own ontology's database
	// while another question runs beside it, and the other question ending
	// takes only its own token away.
	t.Run("routes each question's reads to its own database", func(t *testing.T) {
		a, b := newHarness(t), newHarness(t)
		// b asks load-2 of ont-2, bound to tenant-2, through a's proxy.
		b.task.runner.proxy = a.task.runner.proxy
		b.store.ontology = &model.FoundryOntology{ID: "ont-2", WorkspaceID: "ws-1", TenantID: "tenant-2", ProjectID: "proj-1"}
		b.store.tenant = &ports.Database{TenantID: "tenant-2", WorkspaceID: "ws-1", ProjectID: "proj-1"}
		b.store.load = &model.FoundryLoad{ID: "load-2", OntologyID: "ont-2", VersionID: "ver-3", Version: 3, MarkerVersion: 3, Status: model.FoundryLoadReady}
		b.store.version.OntologyID = "ont-2"
		qb := question(1)
		qb.ID, qb.OntologyID, qb.LoadID = "q-b", "ont-2", "load-2"

		var mu sync.Mutex
		var failures []string
		fail := func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			failures = append(failures, fmt.Sprintf(format, args...))
		}
		read := func(target engine.HelixTarget, token, from string, want int) {
			code, err := postQuery(target, token, `{"request_type":"read","query":{"from":"`+from+`"}}`, nil)
			if err != nil || code != want {
				fail("%s: status %d (%v), want %d", from, code, err, want)
			}
		}
		result := &agentv1.AskEvent{Kind: &agentv1.AskEvent_ResultJson{ResultJson: answeredResult}}
		aRead, bDone, bToken := make(chan struct{}), make(chan struct{}), make(chan string, 1)
		a.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
			target, err := helixTarget(req)
			if err != nil {
				close(aRead)
				return status.Error(codes.Internal, err.Error())
			}
			read(target, target.Token, "a", http.StatusOK)
			close(aRead)
			select {
			case <-bDone:
			case <-time.After(5 * time.Second):
				fail("b's attempt never ended")
			}
			read(target, target.Token, "a after b", http.StatusOK)
			select {
			case token := <-bToken:
				read(target, token, "b's token after b", http.StatusUnauthorized)
			default:
				fail("b never read")
			}
			return stream.Send(result)
		}
		b.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
			select {
			case <-aRead:
			case <-time.After(5 * time.Second):
				fail("a never read")
			}
			target, err := helixTarget(req)
			if err != nil {
				return status.Error(codes.Internal, err.Error())
			}
			bToken <- target.Token
			read(target, target.Token, "b", http.StatusOK)
			return stream.Send(result)
		}

		aSettled := make(chan []model.FoundryQuestionOutcome, 1)
		go func() { aSettled <- a.run(t, question(1)) }()
		bOutcomes := b.run(t, qb)
		close(bDone)
		aOutcomes := <-aSettled

		if len(failures) != 0 {
			t.Fatalf("reads: %v", failures)
		}
		for name, settled := range map[string][]model.FoundryQuestionOutcome{"a": aOutcomes, "b": bOutcomes} {
			if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
				t.Fatalf("%s settled %+v", name, settled)
			}
		}
		want := []string{
			`tenant-1 {"query":{"from":"a"},"request_type":"read"}`,
			`tenant-2 {"query":{"from":"b"},"request_type":"read"}`,
			`tenant-1 {"query":{"from":"a after b"},"request_type":"read"}`,
		}
		if fmt.Sprint(a.gateway.bodies) != fmt.Sprint(want) || len(b.gateway.bodies) != 0 {
			t.Fatalf("the gateway saw %v, b's own proxy %v", a.gateway.bodies, b.gateway.bodies)
		}
		reqA, _ := decodeAsk(t, a.agent.calls()[0])
		reqB, _ := decodeAsk(t, b.agent.calls()[0])
		if reqA.Database != "tenant-1" || reqA.Load != "load-1" || reqB.Database != "tenant-2" || reqB.Load != "load-2" ||
			reqA.Helix.URL != reqB.Helix.URL || reqA.Helix.Token == reqB.Helix.Token {
			t.Fatalf("a asked %s/%s at %+v, b %s/%s at %+v", reqA.Database, reqA.Load, reqA.Helix, reqB.Database, reqB.Load, reqB.Helix)
		}
	})

	// A question's token is good for reads alone: a write however it is
	// spelled, a durable write's header and another database's are refused,
	// and none reaches the gateway, while a read beside them goes through.
	t.Run("refuses writes through a question's token", func(t *testing.T) {
		h := newHarness(t)
		var mu sync.Mutex
		got := map[string]int{}
		h.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
			target, err := helixTarget(req)
			if err != nil {
				return status.Error(codes.Internal, err.Error())
			}
			for name, tc := range map[string]struct {
				body    string
				headers map[string]string
			}{
				"a read":                {`{"request_type":"read","query":{}}`, nil},
				"a write":               {`{"request_type":"write","query":{}}`, nil},
				"a write after a read":  {`{"request_type":"read","request_type":"write","query":{}}`, nil},
				"the camel-case alias":  {`{"request_type":"read","requestType":"write","query":{}}`, nil},
				"an await-durable read": {`{"request_type":"read","query":{}}`, map[string]string{"X-Helix-Await-Durable": "true"}},
				"another database":      {`{"request_type":"read","query":{}}`, map[string]string{"X-Helix-Tenant-ID": "tenant-2"}},
			} {
				code, err := postQuery(target, target.Token, tc.body, tc.headers)
				if err != nil {
					return status.Error(codes.Internal, err.Error())
				}
				mu.Lock()
				got[name] = code
				mu.Unlock()
			}
			return stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_ResultJson{ResultJson: answeredResult}})
		}
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		mu.Lock()
		defer mu.Unlock()
		want := map[string]int{
			"a read": http.StatusOK, "a write": http.StatusForbidden, "a write after a read": http.StatusForbidden,
			"the camel-case alias": http.StatusForbidden, "an await-durable read": http.StatusBadRequest, "another database": http.StatusBadRequest,
		}
		if !maps.Equal(got, want) {
			t.Fatalf("statuses = %v, want %v", got, want)
		}
		if len(h.gateway.bodies) != 1 || h.gateway.bodies[0] != `tenant-1 {"query":{},"request_type":"read"}` {
			t.Fatalf("the gateway saw %v", h.gateway.bodies)
		}
	})
}

func TestCancel(t *testing.T) {
	// A cancel takes the lease: the next event flush finds it gone, the call
	// is cancelled, nothing more is stored or settled, and the boost is
	// released.
	t.Run("stops the run at the next flush and settles nothing", func(t *testing.T) {
		h := newHarness(t)
		h.store.cancelAfter = 1
		stopped := make(chan struct{})
		h.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
			defer close(stopped)
			if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: askEvents[0]}}); err != nil {
				return err
			}
			for {
				select {
				case <-stream.Context().Done():
					return stream.Context().Err()
				case <-time.After(10 * time.Millisecond):
					if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: askEvents[1]}}); err != nil {
						return err
					}
				}
			}
		}
		start := time.Now()
		if settled := h.run(t, question(1)); len(settled) != 0 {
			t.Fatalf("a cancelled question was settled: %+v", settled)
		}
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("the agent's call was not cancelled")
		}
		if time.Since(start) > 5*time.Second || len(h.store.released) != 1 {
			t.Fatalf("took %s, released %+v", time.Since(start), h.store.released)
		}
	})

	// A renewal that finds the lease gone stops the attempt the same way.
	t.Run("stops on a lost renewal", func(t *testing.T) {
		h := newHarness(t)
		h.task.cfg.Lease = 33 * time.Second // renews every second
		h.store.cancelled = true
		h.agent.ask = func(_ string, stream agentv1.Agent_AskServer) error {
			<-stream.Context().Done()
			return stream.Context().Err()
		}
		if settled := h.run(t, question(1)); len(settled) != 0 || h.store.renews == 0 {
			t.Fatalf("settled %+v after %d renewals", settled, h.store.renews)
		}
	})

	// The boost locks the question under its lease first: one that finds the
	// lease gone (a cancel came before the attempt got going) stops before
	// the agent is asked or the database read, and settles nothing.
	t.Run("stops before asking when its boost finds the lease gone", func(t *testing.T) {
		h := newHarness(t)
		h.store.acquireErr = foundrystore.ErrNotFound
		if settled := h.run(t, question(1)); len(settled) != 0 {
			t.Fatalf("a cancelled question was settled: %+v", settled)
		}
		if len(h.agent.calls()) != 0 || len(h.gateway.bodies) != 0 || len(h.store.released) != 0 {
			t.Fatalf("asked %d times, read %v, released %+v", len(h.agent.calls()), h.gateway.bodies, h.store.released)
		}
	})
}

func TestRetries(t *testing.T) {
	// failing sends the first events of askEvents, and with any spentEvents,
	// then fails.
	failing := func(code codes.Code, events int) func(string, agentv1.Agent_AskServer) error {
		return func(_ string, stream agentv1.Agent_AskServer) error {
			sent := slices.Clone(askEvents[:events])
			if events > 0 {
				sent = append(sent, spentEvents...)
			}
			for _, e := range sent {
				if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: e}}); err != nil {
					return err
				}
			}
			return status.Error(code, "no")
		}
	}

	// An attempt with no result is charged what the agent last said it had
	// spent, and its events stay.
	t.Run("retries an agent that stopped, charging a started attempt what it spent", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ask = failing(codes.Unavailable, 2)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].RetryAt == nil || settled[0].Uncounted || settled[0].Spend.USDMicros != 12_000 {
			t.Fatalf("settled %+v", settled)
		}
		if !settled[0].RetryAt.Equal(h.task.now().Add(h.task.cfg.RetryBackoff)) || len(h.store.events) != 2 || len(h.store.released) != 1 {
			t.Fatalf("retry at %s, %d events, released %+v", settled[0].RetryAt, len(h.store.events), h.store.released)
		}
	})

	t.Run("gives up after its last attempt", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ask = failing(codes.Unavailable, 0)
		settled := h.run(t, question(2))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || !strings.Contains(settled[0].Error, "gave up after 2 attempts") ||
			settled[0].Spend.USDMicros != 0 {
			t.Fatalf("settled %+v", settled)
		}
	})

	t.Run("gives a busy agent's attempt back", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ask = failing(codes.ResourceExhausted, 0)
		settled := h.run(t, question(2))
		if len(settled) != 1 || settled[0].RetryAt == nil || !settled[0].Uncounted || settled[0].Spend.USDMicros != 0 {
			t.Fatalf("settled %+v", settled)
		}
	})

	// An agent that turned the call away after it began had spent, so its
	// attempt is counted: only an attempt charged nothing is given back.
	t.Run("counts a busy agent's attempt that began", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ask = failing(codes.ResourceExhausted, 2)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].RetryAt == nil || settled[0].Uncounted || settled[0].Spend.USDMicros != 12_000 {
			t.Fatalf("settled %+v", settled)
		}
		h = newHarness(t)
		h.agent.ask = failing(codes.ResourceExhausted, 2)
		settled = h.run(t, question(2))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || !strings.Contains(settled[0].Error, "gave up after 2 attempts") ||
			settled[0].Spend.USDMicros != 12_000 {
			t.Fatalf("settled %+v", settled)
		}
	})

	// The agent's internal error is its bug on this question: retried once,
	// whatever max_attempts says, so a raised max_attempts can't pay for a
	// panic more often, and logged as an error with its code and
	// description; the stored copy is any stopped attempt's. Other codes
	// still retry to max_attempts, warned of.
	t.Run("retries the agent's internal error once", func(t *testing.T) {
		const description = "the ask failed: a panic at crates/x.rs:1:2: boom"
		const says = "the question stopped before an answer; Helix will retry"
		for name, tc := range map[string]struct {
			code             codes.Code
			attempt          int
			retried          bool
			says, level, not string
		}{
			"an internal error on the first attempt":     {codes.Internal, 1, true, says, "ERROR", "WARN"},
			"an internal error on the second attempt":    {codes.Internal, 2, false, says + " (gave up after 2 attempts)", "ERROR", "WARN"},
			"an unavailable agent on the second attempt": {codes.Unavailable, 2, true, says, "WARN", "ERROR"},
			"an unknown error on the second attempt":     {codes.Unknown, 2, true, says, "WARN", "ERROR"},
			"an unavailable agent on the last attempt":   {codes.Unavailable, 5, false, says + " (gave up after 5 attempts)", "WARN", "ERROR"},
		} {
			h := newHarness(t)
			h.task.cfg.MaxAttempts = 5
			h.agent.ask = func(string, agentv1.Agent_AskServer) error { return status.Error(tc.code, description) }
			settled, logged := h.runLogged(t, question(tc.attempt))
			if len(settled) != 1 || settled[0].Error != tc.says || (settled[0].RetryAt != nil) != tc.retried ||
				(settled[0].Status == model.FoundryQuestionFailed) == tc.retried || settled[0].Uncounted {
				t.Fatalf("%s: settled %+v", name, settled)
			}
			if !strings.Contains(logged, `"level":"`+tc.level+`","msg":"question attempt failed"`) ||
				strings.Contains(logged, `"level":"`+tc.not+`","msg":"question attempt failed"`) ||
				strings.Contains(logged, `"code":"Internal","description":"`+description+`"`) != (tc.code == codes.Internal) {
				t.Fatalf("%s: logged %s", name, logged)
			}
		}
	})

	// A failed flush keeps its events for the next one, so none is lost or reordered.
	t.Run("keeps events a flush failed to store", func(t *testing.T) {
		h := newHarness(t)
		h.store.appendErr = errors.New("connection reset")
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered || len(h.store.events) != len(askEvents) {
			t.Fatalf("settled %+v with %d events", settled, len(h.store.events))
		}
		for i, e := range h.store.events {
			if string(e) != askEvents[i] {
				t.Fatalf("event %d = %s", i, e)
			}
		}
	})

	t.Run("retries an unreadable answer", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ask = answer(`{"status":"answered","queries":[],"usage":{"input":1,"cache_read":0,"cache_write":0,"output":1,"usd":0}}`)
		if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].RetryAt == nil {
			t.Fatalf("settled %+v", settled)
		}
	})

	// A worker that stops before the agent began gives the question back, its
	// attempt uncounted and charged nothing, whatever attempt it was.
	t.Run("gives a stopping worker's attempt back", func(t *testing.T) {
		for _, n := range []int{1, 2} {
			h := newHarness(t)
			ctx, cancel := context.WithCancel(context.Background())
			h.agent.ask = stoppedAfter(h, cancel, 0)
			h.task.process(ctx, question(n))
			if len(h.store.settled) != 1 || h.store.settled[0].RetryAt == nil || !h.store.settled[0].Uncounted || h.store.settled[0].Spend.USDMicros != 0 {
				t.Fatalf("attempt %d: settled %+v", n, h.store.settled)
			}
		}
	})

	// One it stops after the agent began is charged what it had spent, as any
	// attempt that stopped before its result, so it is counted: max_attempts
	// bounds how often a question is paid for.
	t.Run("counts a stopping worker's attempt that began, charged what it spent", func(t *testing.T) {
		h := newHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		h.agent.ask = stoppedAfter(h, cancel, 2)
		h.task.process(ctx, question(1))
		settled := h.store.settled
		if len(settled) != 1 || settled[0].RetryAt == nil || settled[0].Uncounted || settled[0].Spend.USDMicros != 12_000 ||
			settled[0].Error != "the question stopped before an answer; Helix will retry" || len(h.store.events) != 2 {
			t.Fatalf("settled %+v with %d events", settled, len(h.store.events))
		}
	})

	t.Run("fails a question stopped on its last attempt", func(t *testing.T) {
		h := newHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		h.agent.ask = stoppedAfter(h, cancel, 2)
		h.task.process(ctx, question(2))
		settled := h.store.settled
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || settled[0].RetryAt != nil ||
			settled[0].Error != "the question stopped before an answer; Helix will retry (gave up after 2 attempts)" || settled[0].Spend.USDMicros != 12_000 {
			t.Fatalf("settled %+v", settled)
		}
	})

	// A result whose asker's access couldn't be read again isn't kept, and
	// the attempt is retried: it began, so it is counted and charged what its
	// result says it spent, also when the worker stops meanwhile.
	t.Run("counts an attempt whose result wasn't kept, charged what it spent", func(t *testing.T) {
		for name, stops := range map[string]bool{"while the worker runs": false, "while the worker stops": true} {
			h, q := granteeHarness(t)
			ctx, cancel := context.WithCancel(context.Background())
			answerIt := h.agent.ask
			h.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
				// The next read of its access, after the answer, fails.
				h.store.mu.Lock()
				h.store.botErr = errors.New("connection reset")
				if stops {
					h.store.onBotScope = cancel
				}
				h.store.mu.Unlock()
				return answerIt(req, stream)
			}
			h.task.process(ctx, q)
			cancel()
			settled := h.store.settled
			if len(settled) != 1 || settled[0].RetryAt == nil || settled[0].Uncounted || settled[0].Result != nil ||
				settled[0].Error != "could not read your access; Helix will retry" || settled[0].Spend.USDMicros != 31_000 {
				t.Fatalf("%s: settled %+v", name, settled)
			}
		}
	})

	// A result alone says the attempt began, whatever events came before it:
	// one the agent sent no event of, not kept while the worker stops, is
	// still counted and charged what it spent, never given back with a charge
	// (which the store refuses).
	t.Run("counts an attempt whose result came with no event", func(t *testing.T) {
		h, q := granteeHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		h.agent.ask = func(_ string, stream agentv1.Agent_AskServer) error {
			h.store.mu.Lock()
			h.store.botErr, h.store.onBotScope = errors.New("connection reset"), cancel
			h.store.mu.Unlock()
			return stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_ResultJson{ResultJson: answeredResult}})
		}
		h.task.process(ctx, q)
		cancel()
		settled := h.store.settled
		if len(settled) != 1 || settled[0].RetryAt == nil || settled[0].Uncounted || settled[0].Result != nil ||
			settled[0].Spend.USDMicros != 31_000 || len(h.store.events) != 0 {
			t.Fatalf("settled %+v with %d events", settled, len(h.store.events))
		}
	})
}

func TestFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(h *harness)
		want  string
	}{
		"another contract":     {func(h *harness) { h.agent.info = &agentv1.GetInfoResponse{ContractVersion: "0.0.1"} }, "speaks contract 0.0.1"},
		"a deleted load":       {func(h *harness) { h.store.load = nil }, "the load was deleted"},
		"a load being deleted": {func(h *harness) { h.store.load.Status = model.FoundryLoadDeleting }, "being deleted"},
		"a deleted ontology":   {func(h *harness) { h.store.ontology = nil }, "deleted"},
		"an agent without Ask": {func(h *harness) {
			h.agent.ask = func(string, agentv1.Agent_AskServer) error { return status.Error(codes.Unimplemented, "no Ask") }
		}, "can't answer this question"},
		"an event with no kind": {func(h *harness) {
			h.agent.ask = func(_ string, stream agentv1.Agent_AskServer) error {
				return stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: `{}`}})
			}
		}, "stopped before an answer"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			tc.setup(h)
			settled := h.run(t, question(2))
			if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || !strings.Contains(settled[0].Error, tc.want) {
				t.Fatalf("settled %+v", settled)
			}
			if len(h.store.acquired) != len(h.store.released) {
				t.Fatalf("acquired %d boosts, released %d", len(h.store.acquired), len(h.store.released))
			}
		})
	}

	// A focus the agent would refuse fails the question before it is asked.
	t.Run("fails a focus that isn't an entity without asking", func(t *testing.T) {
		h := newHarness(t)
		q := question(1)
		q.Focus = json.RawMessage(`{"type":"Customer","id":"scus_1","key":"c1"}`)
		settled := h.run(t, q)
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || !strings.Contains(settled[0].Error, "focus is not an entity") ||
			len(h.agent.calls()) != 0 {
			t.Fatalf("settled %+v after %d calls", settled, len(h.agent.calls()))
		}
	})

	// A question that keeps killing its worker stops without another call.
	t.Run("fails a question past its attempts without asking", func(t *testing.T) {
		h := newHarness(t)
		settled := h.run(t, question(3))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || len(h.agent.calls()) != 0 {
			t.Fatalf("settled %+v after %d calls", settled, len(h.agent.calls()))
		}
	})
}

func TestDrain(t *testing.T) {
	// The worker runs up to foundry.ask.concurrency questions at once, and
	// claims no more while its slots are full.
	h := newHarness(t)
	h.task.slots = make(chan struct{}, 2)
	release := make(chan struct{})
	var mu sync.Mutex
	running := 0
	h.agent.ask = func(_ string, stream agentv1.Agent_AskServer) error {
		mu.Lock()
		running++
		mu.Unlock()
		<-release
		return stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_ResultJson{ResultJson: cannotResult}})
	}
	for i := range 3 {
		q := question(1)
		q.ID = fmt.Sprintf("q-%d", i)
		h.store.claims = append(h.store.claims, q)
	}
	h.task.drain(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := running
		mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d questions running, want 2", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.store.mu.Lock()
	left := len(h.store.claims)
	h.store.mu.Unlock()
	if left != 1 {
		t.Fatalf("%d questions left unclaimed, want 1", left)
	}
	close(release)
	h.task.running.Wait()
	h.task.drain(context.Background())
	h.task.running.Wait()
	if len(h.store.settled) != 3 {
		t.Fatalf("settled %d questions, want 3", len(h.store.settled))
	}
}

// ownKey is a workspace's own Anthropic key in the tests.
const ownKey = "sk-ant-api03-own-sentinel-9876543210"

// withOwnKey makes the workspace's setting its owner's Claude, sealed under
// a test keyring, as the probe left it: reasoning on.
func withOwnKey(t *testing.T, h *harness) {
	t.Helper()
	keys, err := secretbox.NewKeyring("k1", map[string][]byte{"k1": make([]byte, 32)})
	if err != nil {
		t.Fatal(err)
	}
	h.ai.Keyring = keys
	settings, err := json.Marshal(ai.Settings{Provider: ai.Anthropic{}, Models: ai.Roles{
		Draft: ai.Model{Name: "claude-opus-5-5", Price: ai.PriceTable{}}, Ask: ai.Model{Name: "claude-opus-5", Price: ai.PriceTable{}},
		Extract: ai.Model{Name: "claude-haiku-5-5", Price: ai.PriceTable{}}, Verify: ai.Model{Name: "claude-sonnet-5-5", Price: ai.PriceTable{}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	c := &model.FoundryAIConfig{ID: "cfg-1", WorkspaceID: "ws-1", Kind: "anthropic", Settings: settings}
	if c.Secret, err = ai.SealKey(keys, c.ID, engine.NewModelKey(ownKey)); err != nil {
		t.Fatal(err)
	}
	h.store.aiConfig = c
}

// withFreeModel makes the workspace's setting its owner's OpenAI-compatible
// server, its ask model priced free and its drafts at rates, as an owner on
// their own hardware saves it, and has the agent call that kind.
func withFreeModel(t *testing.T, h *harness) {
	t.Helper()
	settings, err := json.Marshal(ai.Settings{
		Provider: ai.Compatible{BaseURL: "https://models.example.com/v1", API: ai.CompatChatCompletions, MaxCallsInFlight: ai.DefaultCallsInFlight},
		Models: ai.Roles{
			Draft: ai.Model{Name: "llama-4", Price: ai.PriceRates{Input: 270, Output: 850}}, Ask: ai.Model{Name: "qwen3-32b", Price: ai.PriceFree{}},
			Extract: ai.Model{Name: "qwen3-32b", Price: ai.PriceFree{}}, Verify: ai.Model{Name: "qwen3-32b", Price: ai.PriceFree{}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.store.aiConfig = &model.FoundryAIConfig{ID: "cfg-free", WorkspaceID: "ws-1", Kind: string(ai.KindCompatible), Settings: settings}
	h.agent.info.Providers = append(h.agent.info.Providers, string(ai.KindCompatible))
}

// runLogged runs an attempt of q with every log line of it captured.
func (h *harness) runLogged(t *testing.T, q *model.FoundryQuestion) ([]model.FoundryQuestionOutcome, string) {
	t.Helper()
	var logs bytes.Buffer
	h.task.process(log.Into(context.Background(), slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))), q)
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	return append([]model.FoundryQuestionOutcome(nil), h.store.settled...), logs.String()
}

// stored is everything the attempt left in the question's rows: its events
// and every outcome settled.
func (h *harness) stored(t *testing.T) string {
	t.Helper()
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	raw, err := json.Marshal(struct {
		Events  []json.RawMessage
		Settled []model.FoundryQuestionOutcome
	}{h.store.events, h.store.settled})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestModelKeys(t *testing.T) {
	// A workspace that brought its own key asks on its own model, the key
	// sealed in its setting going to the agent in the call's metadata alone.
	t.Run("asks on the workspace's own key", func(t *testing.T) {
		h := newHarness(t)
		withOwnKey(t, h)
		settled, logs := h.runLogged(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		_, models := decodeAsk(t, h.agent.calls()[0])
		if !strings.Contains(string(models), `"ask":{"name":"claude-opus-5","price":"table","reasoning":true}`) ||
			fmt.Sprint(h.agent.keys) != "[["+ownKey+"]]" {
			t.Fatalf("models %s, keys %v", models, h.agent.keys)
		}
		// The model asked is logged, from the agent's started event; no key is.
		if !strings.Contains(logs, `"model":"claude-sonnet-5-5"`) || !strings.Contains(logs, `"provider":"anthropic"`) {
			t.Fatalf("log = %s", logs)
		}
		for _, secret := range []string{ownKey, houseKey} {
			if strings.Contains(logs, secret) || strings.Contains(h.stored(t), secret) || strings.Contains(strings.Join(h.agent.calls(), ""), secret) {
				t.Fatalf("a key reached a log, a row or a request")
			}
		}
	})

	// A failed attempt words the provider's failure, and leaves no key in
	// the logs or the question's rows: the house's raised with on-call as
	// Helix's own trouble, the owner's sent to the settings.
	t.Run("words a model's failure and leaks no key", func(t *testing.T) {
		for name, tc := range map[string]struct {
			own  bool
			want string
			ops  bool
		}{
			"Helix's key refused":     {false, "Helix's model account can't take questions right now; on-call has been told, so try again later", true},
			"the owner's key refused": {true, "Claude refused the API key. An owner can enter a new one in Settings › AI models.", false},
		} {
			h := newHarness(t)
			if tc.own {
				withOwnKey(t, h)
			}
			h.agent.ask = answer(failedResult(engine.AskModelAuth))
			settled, logs := h.runLogged(t, question(1))
			if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || settled[0].Error != tc.want {
				t.Fatalf("%s: settled %+v", name, settled)
			}
			if raised := strings.Contains(logs, `"level":"ERROR"`); raised != tc.ops {
				t.Fatalf("%s: raised %v, log %s", name, raised, logs)
			}
			for _, secret := range []string{ownKey, houseKey} {
				if strings.Contains(logs, secret) || strings.Contains(h.stored(t), secret) {
					t.Fatalf("%s: a key reached a log or a row: %s", name, logs)
				}
			}
		}
	})

	// A setting that can't run fails before the agent is asked: a key that
	// doesn't open is the owner's to enter again; a kind the agent doesn't
	// call yet, Helix's to roll out, so the question waits for it.
	t.Run("stops at a setting that can't run", func(t *testing.T) {
		h := newHarness(t)
		withOwnKey(t, h)
		h.store.aiConfig.Secret.Ciphertext[0] ^= 0xff
		settled, logs := h.runLogged(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || !strings.HasPrefix(settled[0].Error, "The stored API key can't be opened") ||
			len(h.agent.calls()) != 0 || strings.Contains(logs, ownKey) {
			t.Fatalf("settled %+v, %d calls", settled, len(h.agent.calls()))
		}
		h = newHarness(t)
		h.agent.info.Providers = []string{"openai"}
		settled = h.run(t, question(1))
		if len(settled) != 1 || settled[0].RetryAt == nil || !strings.Contains(settled[0].Error, "can't call this AI provider") || len(h.agent.calls()) != 0 {
			t.Fatalf("settled %+v, %d calls", settled, len(h.agent.calls()))
		}
	})
}

// A question on a model priced free spends nothing, so it is charged nothing:
// its attempt gives the cap the claim reserved back as it starts, and a stop
// at its limits names no dollars. A priced model keeps its reservation.
func TestFreeModels(t *testing.T) {
	failing := func(events int) func(string, agentv1.Agent_AskServer) error {
		return func(_ string, stream agentv1.Agent_AskServer) error {
			for _, e := range askEvents[:events] {
				if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: e}}); err != nil {
					return err
				}
			}
			return status.Error(codes.Unavailable, "no")
		}
	}

	t.Run("gives the reservation back before asking", func(t *testing.T) {
		h := newHarness(t)
		withFreeModel(t, h)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered || h.store.releases != 1 {
			t.Fatalf("settled %+v, %d releases", settled, h.store.releases)
		}
		if len(h.store.log) == 0 || h.store.log[0] != "release" {
			t.Fatalf("log %v: the reservation goes back before anything else", h.store.log)
		}
		priced := newHarness(t)
		if settled := priced.run(t, question(1)); len(settled) != 1 || priced.store.releases != 0 {
			t.Fatalf("priced: settled %+v, %d releases", settled, priced.store.releases)
		}
	})

	t.Run("charges a stopped attempt nothing", func(t *testing.T) {
		h := newHarness(t)
		withFreeModel(t, h)
		h.agent.ask = failing(2)
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].RetryAt == nil || settled[0].Uncounted || settled[0].Spend.USDMicros != 0 || len(h.store.events) != 2 {
			t.Fatalf("settled %+v, %d events", settled, len(h.store.events))
		}
		// Its last attempt fails it, still charged nothing.
		h = newHarness(t)
		withFreeModel(t, h)
		h.agent.ask = failing(2)
		settled = h.run(t, question(2))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || settled[0].Spend.USDMicros != 0 {
			t.Fatalf("last attempt: settled %+v", settled)
		}
	})

	t.Run("names no dollars at its limits", func(t *testing.T) {
		const free = `{"status":"budget_exhausted","queries":[],"usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":0}}`
		h := newHarness(t)
		withFreeModel(t, h)
		h.agent.ask = answer(free)
		settled := h.run(t, question(1))
		const want = "the question reached its limit of 20 steps or 240 seconds, or the model's context window, before an answer; ask something narrower"
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || settled[0].Error != want || settled[0].Spend.USDMicros != 0 {
			t.Fatalf("settled %+v", settled)
		}
	})

	// A lease lost before the reservation went back stops the attempt before
	// the agent is asked; a release that fails otherwise is logged, and the
	// settle gives the reservation back.
	t.Run("stops when giving the reservation back finds the lease gone", func(t *testing.T) {
		h := newHarness(t)
		withFreeModel(t, h)
		h.store.cancelled = true
		if settled := h.run(t, question(1)); len(settled) != 0 || len(h.agent.calls()) != 0 {
			t.Fatalf("settled %+v, asked %d times", settled, len(h.agent.calls()))
		}
		h = newHarness(t)
		withFreeModel(t, h)
		h.store.releaseErr = errors.New("connection reset")
		settled, logged := h.runLogged(t, question(1))
		if len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered ||
			!strings.Contains(logged, "release a free question's reservation failed") {
			t.Fatalf("settled %+v, logged %s", settled, logged)
		}
	})
}

// The workspace's answer style is read at each attempt and sent only when
// it changes something: a workspace that never set one asks as before.
func TestAnswerStyle(t *testing.T) {
	style := func(t *testing.T, language string, length model.AnswerLength, instruction string) model.AnswerStyle {
		t.Helper()
		s, err := model.NewAnswerStyle(language, length, instruction)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	sentStyle := func(t *testing.T, request string) json.RawMessage {
		t.Helper()
		var req struct {
			Style json.RawMessage `json:"style"`
		}
		if err := json.Unmarshal([]byte(request), &req); err != nil {
			t.Fatal(err)
		}
		return req.Style
	}

	t.Run("sends none for a workspace without one, or whose row is the defaults", func(t *testing.T) {
		for name, settings := range map[string]map[string]model.FoundryAnswerSettings{
			"no row":              nil,
			"a row of defaults":   {"ws-1": {WorkspaceID: "ws-1", CompactWidgets: true, UpdatedByUserID: "user-ada"}},
			"another workspace's": {"ws-2": {WorkspaceID: "ws-2", Style: style(t, "fr", model.AnswerShort, "Bref.")}},
		} {
			h := newHarness(t)
			h.store.answerSettings = settings
			if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
				t.Fatalf("%s: settled %+v", name, settled)
			}
			calls := h.agent.calls()
			if len(calls) != 1 || strings.Contains(calls[0], `"style"`) {
				t.Fatalf("%s: sent %v", name, calls)
			}
		}
	})

	t.Run("sends the workspace's style, as it is at each attempt", func(t *testing.T) {
		h := newHarness(t)
		h.store.answerSettings = map[string]model.FoundryAnswerSettings{"ws-1": {WorkspaceID: "ws-1",
			Style: style(t, "pt-br", model.AnswerShort, "Lead with the figure.")}}
		answer := h.agent.ask
		h.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
			// The first attempt stops; an admin changes the style before the next.
			h.store.mu.Lock()
			h.store.answerSettings["ws-1"] = model.FoundryAnswerSettings{WorkspaceID: "ws-1", Style: style(t, "", model.AnswerDetailed, "")}
			h.store.mu.Unlock()
			h.agent.mu.Lock()
			h.agent.ask = answer
			h.agent.mu.Unlock()
			return status.Error(codes.Unavailable, "no")
		}
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].RetryAt == nil {
			t.Fatalf("settled %+v", settled)
		}
		h.run(t, question(2))
		calls := h.agent.calls()
		if len(calls) != 2 {
			t.Fatalf("%d calls", len(calls))
		}
		if got := string(sentStyle(t, calls[0])); got != `{"language":"pt-BR","length":"short","instruction":"Lead with the figure."}` {
			t.Errorf("first attempt's style %s", got)
		}
		if got := string(sentStyle(t, calls[1])); got != `{"length":"detailed"}` {
			t.Errorf("second attempt's style %s", got)
		}
	})

	t.Run("retries an attempt whose style it couldn't read, before calling the agent", func(t *testing.T) {
		h := newHarness(t)
		h.store.answerErr = errors.New("connection reset")
		settled := h.run(t, question(1))
		if len(settled) != 1 || settled[0].RetryAt == nil || settled[0].Spend.USDMicros != 0 ||
			settled[0].Error != "could not read the workspace's answer settings; Helix will retry" {
			t.Fatalf("settled %+v", settled)
		}
		if calls := h.agent.calls(); len(calls) != 0 {
			t.Fatalf("the agent was called: %v", calls)
		}
	})
}
