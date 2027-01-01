package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// reloadStore adds reloads to foundryStore: what QueueFoundryReload was
// handed and the plan's refusals as the store says them, the generations
// versions name, and the subgraph rows the current load answers.
type reloadStore struct {
	*foundryStore
	generations   map[string]*foundrymodel.OntologyGeneration
	generationErr error
	// plans are the plans QueueFoundryReload was handed; queueErr refuses each.
	plans    []*foundrymodel.FoundryReloadPlan
	queueErr error
	// rows answer ListFoundryLoadSubgraphs, which records the reads it was
	// handed; rowsErr fails it.
	rows    []foundrymodel.FoundryLoadSubgraph
	reads   []foundrymodel.FoundryReloadReads
	rowsErr error
}

func (s *reloadStore) GetOntologyGeneration(_ context.Context, ontologyID, id string) (*foundrymodel.OntologyGeneration, error) {
	if s.generationErr != nil {
		return nil, s.generationErr
	}
	if g, ok := s.generations[id]; ok && g.OntologyID == ontologyID {
		return g, nil
	}
	return nil, foundrystore.ErrNotFound
}

// QueueFoundryReload stands for the store's: the plan's own refusals, then
// the job, queued against the load at the plan's version.
func (s *reloadStore) QueueFoundryReload(_ context.Context, workspaceID, ontologyID, loadID string, plan *foundrymodel.FoundryReloadPlan,
	job *foundrymodel.FoundryGraphJob) (*foundrymodel.FoundryGraphJob, error) {
	s.plans = append(s.plans, plan)
	switch {
	case s.queueErr != nil:
		return nil, s.queueErr
	case plan.Refused != nil:
		return nil, plan.Refused
	case plan.SourcesRefused != nil:
		return nil, plan.SourcesRefused
	}
	reload := plan.Reload
	queued := *job
	queued.WorkspaceID, queued.OntologyID, queued.LoadID, queued.VersionID = workspaceID, ontologyID, loadID, plan.VersionID
	queued.Kind, queued.Reload, queued.Status, queued.CreatedAt = foundrymodel.FoundryGraphJobReload, &reload, foundrymodel.FoundryGraphJobQueued, time.Now()
	s.jobs = append(s.jobs, &queued)
	return &queued, nil
}

func (s *reloadStore) ListFoundryLoadSubgraphs(_ context.Context, _ *foundrymodel.FoundryOntology, _ *foundrymodel.FoundryLoad,
	reads foundrymodel.FoundryReloadReads) ([]foundrymodel.FoundryLoadSubgraph, error) {
	s.reads = append(s.reads, reads)
	return s.rows, s.rowsErr
}

// A grantee here holds no grants, and no load records its tables'
// snapshots: GetFoundryLoad reads both for a grantee's load.
func (s *reloadStore) ListFoundryAccessGrants(context.Context, string, []access.Principal) ([]foundrymodel.FoundryAccessGrant, error) {
	return nil, nil
}

func (s *reloadStore) ListFoundryLoadSources(context.Context, []string) (map[string][]foundrymodel.FoundryLoadSource, error) {
	return nil, nil
}

// Nor any subgraph grant, which a grantee's grants read beside them.
func (s *reloadStore) ListFoundryAccessSubgraphGrants(context.Context, string, []access.Principal) ([]foundrymodel.FoundryAccessSubgraphGrant, error) {
	return nil, nil
}

// reloadOntologyTOML declares core (Customer) and billing (Invoice): both
// read the customers table, billing the invoices table too.
const reloadOntologyTOML = `
[subgraphs.core]
description = "Customers."
[subgraphs.billing]
description = "Invoices."
[types.Customer]
subgraph = "core"
description = "A customer."
props = { name = "string" }
[types.Invoice]
subgraph = "billing"
description = "A bill."
props = { total = "float", customer_name = "string" }
`

func reloadMappingsTOML(extra string) string {
	return fmt.Sprintf(`
[mappings.customers]
source = %q
[mappings.customers.bind.customer]
type = "Customer"
props = { name = "name" }
missing = "create"
[mappings.billed]
source = %q
[mappings.billed.bind.invoice]
type = "Invoice"
props = { customer_name = "name" }
missing = "create"
[mappings.invoices]
source = %q
[mappings.invoices.bind.invoice]
type = "Invoice"
props = { total = "total" }
missing = "create"
`, engine.TableSourceID("conn-1", "customers"), engine.TableSourceID("conn-1", "customers"),
		engine.TableSourceID("conn-1", "invoices")) + extra
}

// reloadVersion is version number of ont-1, drafted by gen-1, ended as
// draftStatus; split declares its subgraphs.
func reloadVersion(t *testing.T, number int, draftStatus string, split bool, extraMappings string) *foundrymodel.OntologyVersion {
	t.Helper()
	ontology := "[types.Customer]\ndescription = \"A customer.\"\n"
	mappings := ""
	if split {
		ontology, mappings = reloadOntologyTOML, reloadMappingsTOML(extraMappings)
	}
	def, err := json.Marshal(map[string]any{"format": "agent_bundle", "status": draftStatus, "ontology_toml": ontology, "mappings_toml": mappings,
		"rules": map[string]int{"count": 0, "evaluated": 0}})
	if err != nil {
		t.Fatal(err)
	}
	subgraphs, err := foundrymodel.OntologySubgraphs(ontology)
	if err != nil {
		t.Fatal(err)
	}
	gen, scope := "gen-1", []string{}
	return &foundrymodel.OntologyVersion{
		ID: fmt.Sprintf("v%d", number), WorkspaceID: "ws-1", OntologyID: "ont-1", Version: number, Format: foundrymodel.OntologyFormatAgentBundle,
		Source: foundrymodel.OntologySourceGenerated, GenerationID: &gen, Definition: def, Subgraphs: subgraphs, DocumentSetIDs: &scope,
	}
}

// reloadService has ont-1 split, at current version v8, its current load
// load-1 ready at v8 and load-2 an older ready load; v7 declares no
// subgraphs, v9 and v10 are split drafts, v11 enriches people and v12 ended
// out of budget. Reloads are on; moving a load in place is off.
func reloadService(t *testing.T) (*Service, *reloadStore) {
	t.Helper()
	s, base, _ := foundryService(t)
	store := &reloadStore{foundryStore: base, generations: map[string]*foundrymodel.OntologyGeneration{
		"gen-1": {ID: "gen-1", OntologyID: "ont-1", Input: foundrymodel.OntologyGenerationInput{Tables: []foundrymodel.OntologyGenerationTable{
			{ConnectorID: "conn-1", Table: "customers"}, {ConnectorID: "conn-1", Table: "invoices"},
		}}},
	}}
	store.versions = append(store.versions,
		reloadVersion(t, 7, "done", false, ""), reloadVersion(t, 8, "done", true, ""), reloadVersion(t, 9, "done", true, ""),
		reloadVersion(t, 10, "done", true, ""),
		reloadVersion(t, 11, "done", true, "[enrichments.people]\ntype = \"Customer\"\nclues = { email = \"name\" }\n"),
		reloadVersion(t, 12, "budget_exhausted", true, ""))
	now := time.Now()
	for _, l := range []*foundrymodel.FoundryLoad{
		{ID: "load-2", VersionID: "v8", Version: 8},
		{ID: "load-1", VersionID: "v8", Version: 8},
	} {
		l.WorkspaceID, l.OntologyID, l.MarkerVersion, l.Status, l.CreatedAt, l.FinishedAt = "ws-1", "ont-1", l.Version, foundrymodel.FoundryLoadReady, now, &now
		store.loads = append(store.loads, l)
	}
	current, version := "load-1", "v8"
	store.ontologies["ont-1"].CurrentLoadID, store.ontologies["ont-1"].CurrentVersionID = &current, &version
	s.deps.DB = store
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = true
	return s, store
}

func reloadRequest(token string, subgraphs ...string) *foundryv1.ReloadFoundryLoadRequest {
	return &foundryv1.ReloadFoundryLoadRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "load-1", Subgraphs: subgraphs, ClientToken: token}
}

var asReloader = ports.WithActor(context.Background(), person)

// wantStatus fails unless err is code with message.
func wantStatus(t *testing.T, name string, err error, code codes.Code, message string) {
	t.Helper()
	if status.Code(err) != code || status.Convert(err).Message() != message {
		t.Errorf("%s: %v, want %s %q", name, err, code, message)
	}
}

// A person's reload of the current load's subgraphs is queued as a reload
// job of that load at its version, answered with the load; the same click
// again returns it, and the token anything else asks for is refused.
func TestReloadFoundryLoad(t *testing.T) {
	s, store := reloadService(t)
	resp, err := s.ReloadFoundryLoad(asReloader, reloadRequest("r-1", "billing"))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.plans) != 1 {
		t.Fatalf("plans = %+v", store.plans)
	}
	plan := store.plans[0]
	if plan.VersionID != "v8" || plan.Version != 8 || plan.Refused != nil || plan.SourcesRefused != nil {
		t.Fatalf("plan = %+v", plan)
	}
	if _, remap := plan.Reload.RemapFrom(); remap || strings.Join(plan.Reload.Subgraphs(), ",") != "billing" {
		t.Fatalf("selection = %+v", plan.Reload)
	}
	job := store.jobs[len(store.jobs)-1]
	if job.LoadID != "load-1" || job.ClientToken == nil || *job.ClientToken != "r-1" || job.RequestedByUserID == nil || *job.RequestedByUserID != "user-1" {
		t.Fatalf("job = %+v", job)
	}
	l := resp.GetLoad()
	if l.GetId() != "load-1" || !l.GetCurrent() || len(l.GetJobs()) != 1 {
		t.Fatalf("load = %+v", l)
	}
	if j := l.GetJobs()[0]; j.GetKind() != "reload" || strings.Join(j.GetSubgraphs(), ",") != "billing" || j.GetId() != job.ID {
		t.Fatalf("job = %+v", j)
	}

	// The same click again: the same load, nothing queued anew.
	again, err := s.ReloadFoundryLoad(asReloader, reloadRequest("r-1", "billing"))
	if err != nil || again.GetLoad().GetId() != "load-1" || len(store.plans) != 1 {
		t.Fatalf("replay = (%+v, %v), %d plans", again, err, len(store.plans))
	}
	// Its job moved with the load to a split of its version: still the same reload.
	store.splitOf = map[string]string{"v9": "v8"}
	store.load("load-1").VersionID = "v9"
	if _, err := s.ReloadFoundryLoad(asReloader, reloadRequest("r-1", "billing")); err != nil || len(store.plans) != 1 {
		t.Fatalf("replay after the load moved to a split: %v", err)
	}
	// Sent naming the version it was made at, or the one the load is at now.
	for _, v := range []string{"v8", "v9"} {
		named := reloadRequest("r-1", "billing")
		named.VersionId = ptr(v)
		if _, err := s.ReloadFoundryLoad(asReloader, named); err != nil || len(store.plans) != 1 {
			t.Fatalf("replay naming %s after the load moved to a split: %v", v, err)
		}
	}
	store.load("load-1").VersionID, store.splitOf = "v8", nil
	// At a version that is no split of the one it was made at: another reload.
	job.VersionID = "v10"
	_, err = s.ReloadFoundryLoad(asReloader, reloadRequest("r-1", "billing"))
	wantStatus(t, "another version", err, codes.InvalidArgument, foundrymodel.FoundryReloadTokenReused.Message)
	job.VersionID = "v8"

	reused := map[string]*foundryv1.ReloadFoundryLoadRequest{
		"another selection": reloadRequest("r-1", "billing", "core"),
		"another load": func() *foundryv1.ReloadFoundryLoadRequest {
			r := reloadRequest("r-1", "billing")
			r.Id = "load-2"
			return r
		}(),
	}
	for name, req := range reused {
		_, err := s.ReloadFoundryLoad(asReloader, req)
		wantStatus(t, name, err, codes.InvalidArgument, foundrymodel.FoundryReloadTokenReused.Message)
	}
	// The token a load job holds.
	token := "load-token"
	store.jobs = append(store.jobs, &foundrymodel.FoundryGraphJob{ID: "job-load", OntologyID: "ont-1", LoadID: "load-1", VersionID: "v8",
		Kind: foundrymodel.FoundryGraphJobLoad, ClientToken: &token, Status: foundrymodel.FoundryGraphJobSucceeded})
	_, err = s.ReloadFoundryLoad(asReloader, reloadRequest(token, "billing"))
	wantStatus(t, "a load's token", err, codes.InvalidArgument, foundrymodel.FoundryReloadTokenReused.Message)
	// The same token asking to move the load as well.
	s.deps.Cfg.Foundry.Graph.RemapInPlace = true
	remap := reloadRequest("r-1", "billing")
	remap.VersionId = ptr("v9")
	_, err = s.ReloadFoundryLoad(asReloader, remap)
	wantStatus(t, "a remap's token", err, codes.InvalidArgument, foundrymodel.FoundryReloadTokenReused.Message)
	// version_id naming the load's own version is the same reload.
	own := reloadRequest("r-1", "billing")
	own.VersionId = ptr("v8")
	if _, err := s.ReloadFoundryLoad(asReloader, own); err != nil {
		t.Fatalf("the load's own version: %v", err)
	}
}

// With foundry.graph.remap_in_place, a reload naming the ontology's current
// version moves the load to it in place: planned from the load's version,
// replayed only for that version.
func TestReloadFoundryLoadRemaps(t *testing.T) {
	s, store := reloadService(t)
	s.deps.Cfg.Foundry.Graph.RemapInPlace = true
	current := "v9"
	store.ontologies["ont-1"].CurrentVersionID = &current
	req := reloadRequest("m-1", "core")
	req.VersionId = ptr("v9")
	if _, err := s.ReloadFoundryLoad(asReloader, req); err != nil {
		t.Fatal(err)
	}
	plan := store.plans[0]
	if from, remap := plan.Reload.RemapFrom(); !remap || from != "v8" || plan.VersionID != "v9" {
		t.Fatalf("plan = %+v", plan)
	}
	if _, err := s.ReloadFoundryLoad(asReloader, req); err != nil || len(store.plans) != 1 {
		t.Fatalf("replay: %v", err)
	}
	plain := reloadRequest("m-1", "core")
	_, err := s.ReloadFoundryLoad(asReloader, plain)
	wantStatus(t, "the remap's token without its version", err, codes.InvalidArgument, foundrymodel.FoundryReloadTokenReused.Message)
	// Once the job moved the load to v9 (RecordFoundryReloadRemap), the same
	// confirmation sent again is still that remap.
	moved := store.load("load-1")
	moved.VersionID, moved.Version, moved.MarkerVersion = "v9", 9, 9
	if resp, err := s.ReloadFoundryLoad(asReloader, req); err != nil || resp.GetLoad().GetId() != "load-1" || len(store.plans) != 1 {
		t.Fatalf("replay after the move: %v", err)
	}
	_, err = s.ReloadFoundryLoad(asReloader, plain)
	wantStatus(t, "the moved remap's token without its version", err, codes.InvalidArgument, foundrymodel.FoundryReloadTokenReused.Message)
	other := reloadRequest("m-1", "core")
	other.VersionId = ptr("v10")
	_, err = s.ReloadFoundryLoad(asReloader, other)
	wantStatus(t, "the moved remap's token for another version", err, codes.InvalidArgument, foundrymodel.FoundryReloadTokenReused.Message)
}

// Every refusal, with its code and its words, in the order the handler
// checks them.
func TestReloadFoundryLoadRefusals(t *testing.T) {
	key := ports.WithActor(context.Background(), ports.Actor{Source: ports.SourceMCP, WorkspaceID: "ws-1", ServiceCredentialID: "cred-1"})
	many := make([]string, foundrymodel.MaxSubgraphs+1)
	for i := range many {
		many[i] = fmt.Sprintf("s%d", i)
	}
	selection := foundrymodel.ErrFoundryReloadSubgraphs.Error()
	defaults := config.Defaults()
	spent := fmt.Sprintf("the workspace has spent this month's $%.2f of loads", float64(defaults.Foundry.Graph.MonthBudget(time.Now()).CapMicros)/1e6)
	for _, c := range []struct {
		name    string
		ctx     context.Context
		setup   func(*Service, *reloadStore)
		req     func(*foundryv1.ReloadFoundryLoadRequest)
		code    codes.Code
		message string
	}{
		{name: "no token", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.ClientToken = "" },
			code: codes.InvalidArgument, message: "client_token is required, at most 64 characters"},
		{name: "a long token", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.ClientToken = strings.Repeat("t", 65) },
			code: codes.InvalidArgument, message: "client_token is required, at most 64 characters"},
		{name: "no subgraphs", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.Subgraphs = nil }, code: codes.InvalidArgument, message: selection},
		{name: "too many", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.Subgraphs = many }, code: codes.InvalidArgument, message: selection},
		{name: "one twice", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.Subgraphs = []string{"core", "core"} },
			code: codes.InvalidArgument, message: selection},
		{name: "not a name", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.Subgraphs = []string{"Core!"} },
			code: codes.InvalidArgument, message: selection},
		{name: "no id", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.Id = "" }, code: codes.InvalidArgument, message: "id is required"},
		{name: "another workspace's ontology", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.WorkspaceId = "ws-2" },
			code: codes.NotFound, message: "ontology not found"},
		{name: "split off", setup: func(s *Service, _ *reloadStore) { s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = false },
			code: codes.FailedPrecondition, message: "reloading a subgraph is off on this deployment"},
		{name: "an agent's key", ctx: key, code: codes.Unauthenticated, message: "a user is required to reload a subgraph"},
		{name: "no such load", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.Id = "load-404" }, code: codes.NotFound, message: "load not found"},
		{name: "a deleted load", setup: func(_ *Service, st *reloadStore) { st.load("load-1").Status = foundrymodel.FoundryLoadDeleted },
			code: codes.NotFound, message: "load not found"},
		{name: "not the current load", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.Id = "load-2" },
			code: codes.FailedPrecondition, message: foundrymodel.FoundryReloadNotCurrent.Message},
		{name: "being written", setup: func(_ *Service, st *reloadStore) { st.load("load-1").Status = foundrymodel.FoundryLoadWriting },
			code: codes.FailedPrecondition, message: "this load is being written; a subgraph can be reloaded only into a ready or partial load"},
		{name: "moving in place off", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.VersionId = ptr("v9") },
			code: codes.FailedPrecondition, message: "moving the load to another version in place is off on this deployment; load v9 in full"},
		{name: "a version that isn't there", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.VersionId = ptr("v404") },
			code: codes.NotFound, message: "ontology version not found"},
		{name: "no current version", setup: func(s *Service, st *reloadStore) {
			s.deps.Cfg.Foundry.Graph.RemapInPlace = true
			st.ontologies["ont-1"].CurrentVersionID = nil
		}, req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.VersionId = ptr("v9") },
			code: codes.FailedPrecondition, message: "the ontology has no current version to reload into its current load"},
		{name: "not the current version", setup: func(s *Service, _ *reloadStore) { s.deps.Cfg.Foundry.Graph.RemapInPlace = true },
			req:  func(r *foundryv1.ReloadFoundryLoadRequest) { r.VersionId = ptr("v9") },
			code: codes.FailedPrecondition, message: foundrymodel.FoundryReloadNotCurrentVersion(8).Message},
		{name: "a draft that can't be loaded", setup: func(s *Service, st *reloadStore) {
			s.deps.Cfg.Foundry.Graph.RemapInPlace = true
			current := "v12"
			st.ontologies["ont-1"].CurrentVersionID = &current
		}, req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.VersionId = ptr("v12") },
			code: codes.FailedPrecondition, message: "this draft ended as budget_exhausted; only a finished draft can be loaded"},
		{name: "a remap from a whole version", setup: func(s *Service, st *reloadStore) {
			s.deps.Cfg.Foundry.Graph.RemapInPlace = true
			st.load("load-1").VersionID, st.load("load-1").Version = "v7", 7
		}, req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.VersionId = ptr("v8") },
			code: codes.FailedPrecondition, message: foundrymodel.FoundryReloadFromWhole(7, 8).Message},
		{name: "the month spent", setup: func(s *Service, st *reloadStore) {
			st.spent = int64(s.deps.Cfg.Foundry.Graph.MonthBudget(time.Now()).CapMicros)
		}, code: codes.FailedPrecondition, message: spent},
		{name: "a name the version doesn't declare", req: func(r *foundryv1.ReloadFoundryLoadRequest) { r.Subgraphs = []string{"billing", "ops"} },
			code: codes.InvalidArgument, message: "v8 declares no subgraph `ops`"},
		{name: "a whole version", setup: func(_ *Service, st *reloadStore) {
			st.load("load-1").VersionID, st.load("load-1").Version = "v7", 7
		}, code: codes.FailedPrecondition, message: foundrymodel.FoundryReloadWhole(7).Message},
		{name: "enriches people", setup: func(_ *Service, st *reloadStore) {
			st.load("load-1").VersionID, st.load("load-1").Version = "v11", 11
		}, code: codes.FailedPrecondition, message: foundrymodel.FoundryReloadEnriches(11).Message},
		{name: "a table its generation doesn't name", setup: func(_ *Service, st *reloadStore) {
			st.generations["gen-1"].Input.Tables = st.generations["gen-1"].Input.Tables[:1]
		}, code: codes.FailedPrecondition, message: foundrymodel.FoundryReloadNotGenerated(8).Message},
		{name: "its generation can't be read", setup: func(_ *Service, st *reloadStore) { st.generationErr = errors.New("down") },
			code: codes.Internal, message: "get the version's generation: down"},
		{name: "a live job", setup: func(_ *Service, st *reloadStore) { st.queueErr = foundrystore.ErrConflict },
			code: codes.FailedPrecondition, message: "a load or job of this ontology is queued or running; reload once it ends"},
		{name: "the load moved meanwhile", setup: func(_ *Service, st *reloadStore) { st.queueErr = foundrystore.ErrFoundryReloadStale },
			code: codes.Aborted, message: "the load moved to another version while the reload was planned; try again"},
		{name: "gone under the lock", setup: func(_ *Service, st *reloadStore) { st.queueErr = foundrystore.ErrNotFound },
			code: codes.NotFound, message: "load not found"},
		{name: "no positions", setup: func(_ *Service, st *reloadStore) { st.queueErr = foundrymodel.FoundryReloadNoPositions },
			code: codes.FailedPrecondition, message: foundrymodel.FoundryReloadNoPositions.Message},
		{name: "a healing load", setup: func(_ *Service, st *reloadStore) { st.queueErr = foundrymodel.FoundryReloadHealing },
			code: codes.FailedPrecondition, message: foundrymodel.FoundryReloadHealing.Message},
		{name: "never synced", setup: func(_ *Service, st *reloadStore) {
			st.queueErr = foundrymodel.FoundryReloadNeverSynced("Stripe / invoices", "billing")
		}, code: codes.FailedPrecondition, message: "Stripe / invoices has no synced data yet; sync it, then reload `billing`"},
		{name: "a token raced", setup: func(_ *Service, st *reloadStore) { st.queueErr = foundrymodel.FoundryReloadTokenReused },
			code: codes.InvalidArgument, message: foundrymodel.FoundryReloadTokenReused.Message},
		{name: "a database failure", setup: func(_ *Service, st *reloadStore) { st.queueErr = errors.New("down") },
			code: codes.Internal, message: "queue reload: down"},
	} {
		s, store := reloadService(t)
		if c.setup != nil {
			c.setup(s, store)
		}
		req := reloadRequest("r-1", "billing")
		if c.req != nil {
			c.req(req)
		}
		ctx := asReloader
		if c.ctx != nil {
			ctx = c.ctx
		}
		_, err := s.ReloadFoundryLoad(ctx, req)
		wantStatus(t, c.name, err, c.code, c.message)
	}
}

// A grantee never reaches the handler: the access check refuses the method.
func TestGranteeCantReload(t *testing.T) {
	if access.GranteeAdmits(foundryv1.FoundryService_ReloadFoundryLoad_FullMethodName) {
		t.Fatal("a grantee is admitted to ReloadFoundryLoad")
	}
	s, _ := accessService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	for _, who := range []ports.Actor{agent, member} {
		_, err := client.ReloadFoundryLoad(as(who), reloadRequest("r-1", "billing"))
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("%+v: %v", who, err)
		}
	}
}

// The current load says where its subgraphs stand, and the version a remap
// would move it to; no other load, no grantee's and no deployment that
// doesn't split ontologies says any.
func TestFoundryLoadSubgraphsProjection(t *testing.T) {
	refresh := "load-9"
	rows := []foundrymodel.FoundryLoadSubgraph{
		{Name: "billing", Status: foundrymodel.SubgraphFailed{JobID: "job-2", Kind: foundrymodel.FoundryGraphJobReload, Error: "it broke",
			RefreshLoadID: &refresh}, Tables: 2, TablesBehind: 1, SharedWith: []string{"core"}},
		{Name: "core", Status: foundrymodel.SubgraphReady{JobID: "job-1", Kind: foundrymodel.FoundryGraphJobLoad, LoadedAt: time.Unix(100, 0)}, Tables: 1},
	}
	get := func(s *Service, ctx context.Context, id string) *foundryv1.FoundryLoad {
		t.Helper()
		resp, err := s.GetFoundryLoad(ctx, &foundryv1.GetFoundryLoadRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: id})
		if err != nil {
			t.Fatal(err)
		}
		return resp.GetLoad()
	}

	t.Run("the current load's", func(t *testing.T) {
		s, store := reloadService(t)
		store.rows = rows
		l := get(s, context.Background(), "load-1")
		if len(l.GetSubgraphs()) != 2 || l.GetSubgraphs()[0].GetName() != "billing" || l.GetSubgraphs()[0].GetRefreshLoadId() != "load-9" ||
			l.GetSubgraphs()[1].GetStatus() != foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_READY || l.RemapVersionId != nil {
			t.Fatalf("load = %+v", l)
		}
		if len(store.reads) != 1 || store.reads[0].VersionID != "v8" || len(store.reads[0].Subgraphs) != 2 {
			t.Fatalf("reads = %+v", store.reads)
		}
		list, err := s.ListFoundryLoads(context.Background(), &foundryv1.ListFoundryLoadsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range list.GetLoads() {
			if l.GetCurrent() != (len(l.GetSubgraphs()) == 2) {
				t.Fatalf("listed load %s: current %v, %d subgraphs", l.GetId(), l.GetCurrent(), len(l.GetSubgraphs()))
			}
		}
		if l := get(s, context.Background(), "load-2"); len(l.GetSubgraphs()) != 0 {
			t.Fatalf("a load that isn't current: %+v", l.GetSubgraphs())
		}
		store.rowsErr = errors.New("down")
		if _, err := s.GetFoundryLoad(context.Background(), &foundryv1.GetFoundryLoadRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "load-1"}); status.Code(err) != codes.Internal {
			t.Fatalf("a failed read: %v", err)
		}
	})

	t.Run("none when the deployment doesn't split, the version is whole, or for a grantee", func(t *testing.T) {
		s, store := reloadService(t)
		store.rows = rows
		s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = false
		if l := get(s, context.Background(), "load-1"); len(l.GetSubgraphs()) != 0 || len(store.reads) != 0 {
			t.Fatalf("split off: %+v", l.GetSubgraphs())
		}
		s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = true
		store.load("load-1").VersionID = "v7"
		if l := get(s, context.Background(), "load-1"); len(l.GetSubgraphs()) != 0 || len(store.reads) != 0 {
			t.Fatalf("a whole version: %+v", l.GetSubgraphs())
		}
		store.load("load-1").VersionID = "v8"
		grantee := context.WithValue(access.WithCaller(context.Background(), access.Grantee{WorkspaceID: "ws-1", Principal: agentKey}), granteeLoadKey{},
			foundrymodel.FoundryLoadInputs{LoadID: "load-1", VersionID: "v8"})
		if l := get(s, grantee, "load-1"); len(l.GetSubgraphs()) != 0 || l.RemapVersionId != nil || len(store.reads) != 0 {
			t.Fatalf("a grantee: %+v", l)
		}
		list, err := s.ListFoundryLoads(grantee, &foundryv1.ListFoundryLoadsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || len(list.GetLoads()) != 1 || len(list.GetLoads()[0].GetSubgraphs()) != 0 {
			t.Fatalf("a grantee's list = (%+v, %v)", list, err)
		}
	})

	t.Run("the remap only when moving in place is on and both versions split and differ", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			remap   bool
			current string
			want    string
		}{
			{"on, a split current version", true, "v9", "v9"},
			{"off", false, "v9", ""},
			{"the load's own version", true, "v8", ""},
			{"a whole current version", true, "v7", ""},
		} {
			s, store := reloadService(t)
			store.rows = rows
			s.deps.Cfg.Foundry.Graph.RemapInPlace = c.remap
			current := c.current
			store.ontologies["ont-1"].CurrentVersionID = &current
			if got := get(s, context.Background(), "load-1").GetRemapVersionId(); got != c.want {
				t.Errorf("%s: remap_version_id %q, want %q", c.name, got, c.want)
			}
		}
		// The load's own version whole: no subgraphs and no remap.
		s, store := reloadService(t)
		s.deps.Cfg.Foundry.Graph.RemapInPlace = true
		current := "v9"
		store.ontologies["ont-1"].CurrentVersionID = &current
		store.load("load-1").VersionID = "v7"
		if l := get(s, context.Background(), "load-1"); l.RemapVersionId != nil {
			t.Fatalf("a whole load: %+v", l)
		}
	})
}

// Each status maps to its enum value and the fields it carries.
func TestFoundryLoadSubgraphToProto(t *testing.T) {
	at := time.Unix(1_000, 0)
	refresh := "load-9"
	blocked := "a suggested link is being added"
	for _, c := range []struct {
		status foundrymodel.FoundryLoadSubgraphStatus
		want   foundryv1.FoundryLoadSubgraphStatus
		loaded bool
	}{
		{foundrymodel.SubgraphReady{JobID: "j", Kind: foundrymodel.FoundryGraphJobLoad, LoadedAt: at},
			foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_READY, true},
		{foundrymodel.SubgraphPartial{JobID: "j", Kind: foundrymodel.FoundryGraphJobApply, LoadedAt: at, Waiting: 2},
			foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_PARTIAL, true},
		{foundrymodel.SubgraphFailed{JobID: "j", Kind: foundrymodel.FoundryGraphJobReload, EndedAt: at, Error: "broke", RefreshLoadID: &refresh},
			foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_FAILED, false},
		{foundrymodel.SubgraphReloading{JobID: "j", Kind: foundrymodel.FoundryGraphJobReload},
			foundryv1.FoundryLoadSubgraphStatus_FOUNDRY_LOAD_SUBGRAPH_STATUS_RELOADING, false},
	} {
		out := foundryLoadSubgraphToProto(foundrymodel.FoundryLoadSubgraph{Name: "billing", Status: c.status, Tables: 3, TablesBehind: 1,
			DocumentsWaiting: 2, SharedWith: []string{"core"}, Blocked: &blocked, Unsettled: 4})
		if out.GetStatus() != c.want || out.GetJobId() != "j" || out.GetName() != "billing" || out.GetTables() != 3 || out.GetTablesBehind() != 1 ||
			out.GetDocumentsWaiting() != 2 || out.GetSharedWith()[0] != "core" || out.GetBlocked() != blocked || out.GetUnsettled() != 4 ||
			(out.GetLoadedAt() != nil) != c.loaded {
			t.Errorf("%T: %+v", c.status, out)
		}
		if failed, ok := c.status.(foundrymodel.SubgraphFailed); ok && (out.GetError() != failed.Error || out.GetRefreshLoadId() != refresh) {
			t.Errorf("failed: %+v", out)
		}
	}
	if out := foundryLoadSubgraphToProto(foundrymodel.FoundryLoadSubgraph{Name: "core", Status: foundrymodel.SubgraphReady{JobID: "j"}}); out.LoadedAt != nil {
		t.Errorf("a load that recorded no end: %+v", out.LoadedAt)
	}
	defer func() {
		if recover() == nil {
			t.Error("a subgraph with no status doesn't panic")
		}
	}()
	foundryLoadSubgraphToProto(foundrymodel.FoundryLoadSubgraph{Name: "core"})
}

// A reload is one event of its load, counting the subgraphs it selected.
func TestAuditReloadCountsItsSelection(t *testing.T) {
	s, store, ctx, _ := auditService()
	req := &foundryv1.ReloadFoundryLoadRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "load-1", Subgraphs: []string{"billing", "core", "usage"},
		VersionId: ptr("v9"), ClientToken: "r-1"}
	if _, err := call(s, ctx, foundryv1.FoundryService_ReloadFoundryLoad_FullMethodName, req,
		&foundryv1.FoundryLoadResponse{Load: &foundryv1.FoundryLoad{Id: "load-1", Version: "foundry-v9"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	events := store.written()
	if len(events) != 1 || events[0].Action != audit.ActionLoadReloaded || events[0].Details.Count != 3 ||
		events[0].Resource != (audit.Resource{Type: audit.ResourceTypeLoad, ID: "load-1"}) || events[0].Details.Fields["version_id"] != "v9" {
		t.Fatalf("%+v", events)
	}
	// A refused reload records nothing.
	if _, err := call(s, ctx, foundryv1.FoundryService_ReloadFoundryLoad_FullMethodName, req, nil,
		status.Error(codes.FailedPrecondition, foundrymodel.FoundryReloadNotCurrent.Message), nil); err == nil || len(store.written()) != 1 {
		t.Fatalf("a refusal: %v, %d events", err, len(store.written()))
	}
}
