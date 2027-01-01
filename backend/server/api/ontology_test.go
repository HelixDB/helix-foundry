package api

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// ontologyStore adds ontologies, their versions and current pointers to the
// connector store.
type ontologyStore struct {
	*connectorStore
	ontologies map[string]*foundrymodel.FoundryOntology
	versions   []*foundrymodel.OntologyVersion
	// move is what SetCurrentOntologyVersion says it did with the current
	// load (nil: nothing), and movedBy the user each call was made for.
	move    *foundrymodel.FoundryLoadMove
	movedBy []*string
	// splitOf names the version each split is a split of
	// (SameFoundrySplitRoot).
	splitOf map[string]string
}

// GetActiveFoundryAIConfig: no workspace here chose a provider, so model work
// runs on the deployment's default.
func (s *ontologyStore) GetActiveFoundryAIConfig(context.Context, string) (*foundrymodel.FoundryAIConfig, error) {
	return nil, foundrystore.ErrNotFound
}

// LiveOntologyPlan answers none: the fakes hold no subgraph plan, which
// ontology_plans_test.go's real store does.
func (s *ontologyStore) LiveOntologyPlan(context.Context, string) (*foundrymodel.OntologyPlan, error) {
	return nil, foundrystore.ErrNotFound
}

// ListLiveOntologyPlans and ListPlanStepEntries answer none, as
// LiveOntologyPlan does.
func (s *ontologyStore) ListLiveOntologyPlans(context.Context, []string) (map[string]*foundrymodel.OntologyPlan, error) {
	return nil, nil
}

func (s *ontologyStore) ListPlanStepEntries(context.Context, []string) (map[string]int, error) {
	return nil, nil
}

// ListSubgraphReviews answers none.
func (s *ontologyStore) ListSubgraphReviews(context.Context, string) ([]foundrymodel.OntologySubgraphReview, error) {
	return nil, nil
}

func (s *ontologyStore) ListConnectors(_ context.Context, workspaceID string) ([]*foundrymodel.Connector, error) {
	var out []*foundrymodel.Connector
	for _, c := range s.rows {
		if c.WorkspaceID == workspaceID {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *ontologyStore) GetFoundryOntology(_ context.Context, workspaceID, id string) (*foundrymodel.FoundryOntology, error) {
	o, ok := s.ontologies[id]
	if !ok || o.WorkspaceID != workspaceID {
		return nil, foundrystore.ErrNotFound
	}
	copied := *o
	return &copied, nil
}

func (s *ontologyStore) CreateOntologyVersion(_ context.Context, v *foundrymodel.OntologyVersion) error {
	next := 1
	for _, existing := range s.versions {
		if existing.OntologyID == v.OntologyID {
			next++
		}
	}
	copied := *v
	copied.Version, copied.CreatedAt = next, time.Now()
	s.versions = append(s.versions, &copied)
	v.Version = next
	return nil
}

func (s *ontologyStore) GetOntologyVersion(_ context.Context, ontologyID, id string) (*foundrymodel.OntologyVersion, error) {
	for _, v := range s.versions {
		if v.ID == id && v.OntologyID == ontologyID {
			return v, nil
		}
	}
	return nil, foundrystore.ErrNotFound
}

func (s *ontologyStore) GetCurrentOntologyVersion(ctx context.Context, ontologyID string) (*foundrymodel.OntologyVersion, error) {
	o, ok := s.ontologies[ontologyID]
	if !ok || o.CurrentVersionID == nil {
		return nil, foundrystore.ErrNotFound
	}
	return s.GetOntologyVersion(ctx, ontologyID, *o.CurrentVersionID)
}

func (s *ontologyStore) ListOntologyVersions(_ context.Context, ontologyID string, limit int) ([]*foundrymodel.OntologyVersion, error) {
	var out []*foundrymodel.OntologyVersion
	for i := len(s.versions) - 1; i >= 0 && len(out) < limit; i-- {
		if s.versions[i].OntologyID == ontologyID {
			listed := *s.versions[i]
			listed.Definition = nil
			out = append(out, &listed)
		}
	}
	return out, nil
}

// GetOntologyVersionScope is a version's stored scope; a legacy version
// (nil) reads none here, as no set of this fake names an ontology.
func (s *ontologyStore) GetOntologyVersionScope(ctx context.Context, ontologyID, id string) ([]string, error) {
	v, err := s.GetOntologyVersion(ctx, ontologyID, id)
	if err != nil {
		return nil, err
	}
	if v.DocumentSetIDs == nil {
		return []string{}, nil
	}
	return *v.DocumentSetIDs, nil
}

// ListOntologyVersionSources is what a version was stored with, its scope
// as GetOntologyVersionScope reads it.
func (s *ontologyStore) ListOntologyVersionSources(ctx context.Context, ids []string) (map[string]*foundrymodel.OntologyVersionSources, error) {
	out := map[string]*foundrymodel.OntologyVersionSources{}
	for _, v := range s.versions {
		if !slices.Contains(ids, v.ID) {
			continue
		}
		scope, err := s.GetOntologyVersionScope(ctx, v.OntologyID, v.ID)
		if err != nil {
			return nil, err
		}
		out[v.ID] = &foundrymodel.OntologyVersionSources{OntologyID: v.OntologyID, GenerationID: v.GenerationID, DocumentSetIDs: scope, Subgraphs: v.Subgraphs}
	}
	return out, nil
}

// GetOntologyVersionSubgraphs is the list a version was stored with.
func (s *ontologyStore) GetOntologyVersionSubgraphs(ctx context.Context, ontologyID, id string) ([]foundrymodel.OntologyVersionSubgraph, error) {
	v, err := s.GetOntologyVersion(ctx, ontologyID, id)
	if err != nil {
		return nil, err
	}
	return v.Subgraphs, nil
}

func (s *ontologyStore) GetOntologyVersionMappings(ctx context.Context, ontologyID, id string) (string, error) {
	v, err := s.GetOntologyVersion(ctx, ontologyID, id)
	if err != nil || v.Format != foundrymodel.OntologyFormatAgentBundle {
		return "", err
	}
	var def struct {
		MappingsTOML string `json:"mappings_toml"`
	}
	_ = json.Unmarshal(v.Definition, &def) // a draft that doesn't decode routes nothing
	return def.MappingsTOML, nil
}

func (s *ontologyStore) SetCurrentOntologyVersion(_ context.Context, workspaceID, ontologyID, versionID string, expected, by *string) (
	*foundrymodel.FoundryLoadMove, error) {
	o, ok := s.ontologies[ontologyID]
	if !ok || o.WorkspaceID != workspaceID || o.DeletedAt != nil {
		return nil, foundrystore.ErrConflict
	}
	current := o.CurrentVersionID
	if (expected == nil) != (current == nil) || expected != nil && *expected != *current {
		return nil, foundrystore.ErrConflict
	}
	o.CurrentVersionID = &versionID
	s.movedBy = append(s.movedBy, by)
	return s.move, nil
}

// SameFoundrySplitRoot follows splitOf from each version to its root.
func (s *ontologyStore) SameFoundrySplitRoot(_ context.Context, _, a, b string) (bool, error) {
	root := func(v string) string {
		for s.splitOf[v] != "" {
			v = s.splitOf[v]
		}
		return v
	}
	return root(a) == root(b), nil
}

// ontologyService has one Stripe connector with a synced customers table, and
// ontology ont-1 of ws-1 and ont-2 of ws-2.
func ontologyService(t *testing.T) (*Service, *ontologyStore) {
	t.Helper()
	store := &ontologyStore{connectorStore: &connectorStore{rows: map[string]*foundrymodel.Connector{
		"conn-1": {ID: "conn-1", WorkspaceID: "ws-1", Kind: "stripe", Config: []byte(`{}`)},
	}, tables: []*foundrymodel.ConnectorTable{{
		ConnectorID: "conn-1", WorkspaceID: "ws-1", TableName: "customers",
		Columns: []byte(`[{"name":"customer_id"},{"name":"email"}]`),
	}}}, ontologies: map[string]*foundrymodel.FoundryOntology{
		"ont-1": {ID: "ont-1", WorkspaceID: "ws-1", Name: "Billing", ProjectID: "proj-1", TenantID: "tenant-1"},
		"ont-2": {ID: "ont-2", WorkspaceID: "ws-2", Name: "Other", ProjectID: "proj-2", TenantID: "tenant-2"},
	}}
	return &Service{deps: &runtimeDeps{DB: store, AI: hostedAI(t), Allowance: (&allowancetest.Ledger{}).Meter(), Cfg: &config.Config{}}}, store
}

func definition(t *testing.T, table string) *structpb.Struct {
	t.Helper()
	var s structpb.Struct
	raw := `{"entities":[{"name":"Customer","description":"","source":{"connector_id":"conn-1","table":"` + table +
		`"},"primary_key":"customer_id","properties":[{"name":"email","type":"string","description":""}]}],"relationships":[],"rules":[],"constraints":[]}`
	if err := protojson.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

func TestFoundryOntologyRPCs(t *testing.T) {
	ctx := context.Background()

	t.Run("stores a valid version without making it current", func(t *testing.T) {
		s, _ := ontologyService(t)
		resp, err := s.CreateOntologyVersion(ports.WithActor(ctx, person), &foundryv1.CreateOntologyVersionRequest{
			WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: definition(t, "customers"),
		})
		if err != nil {
			t.Fatal(err)
		}
		v := resp.GetVersion()
		if v.GetVersion() != 1 || v.GetIsCurrent() || v.GetSource() != foundryv1.OntologySource_ONTOLOGY_SOURCE_MANUAL ||
			v.GetCreatedByUserId() != "user-1" || len(v.GetDefinition().GetFields()["entities"].GetListValue().GetValues()) != 1 {
			t.Fatalf("version = %+v", v)
		}
		current, err := s.GetCurrentOntologyVersion(ctx, &foundryv1.GetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || current.GetVersion() != nil {
			t.Fatalf("GetCurrentOntologyVersion = (%+v, %v), want no current version", current, err)
		}
	})
	// A hand-written Definition v1 can't be loaded, so it reads no document
	// set; every version says which sets it reads, a legacy one included.
	t.Run("says which document sets each version reads", func(t *testing.T) {
		s, store := ontologyService(t)
		resp, err := s.CreateOntologyVersion(ctx, &foundryv1.CreateOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: definition(t, "customers")})
		if err != nil {
			t.Fatal(err)
		}
		if stored := store.versions[0]; stored.DocumentSetIDs == nil || len(*stored.DocumentSetIDs) != 0 || len(resp.GetVersion().GetDocumentSetIds()) != 0 {
			t.Fatalf("a Definition v1 stores scope %v, answers %v", stored.DocumentSetIDs, resp.GetVersion().GetDocumentSetIds())
		}
		scope := []string{"set-a", "set-b"}
		store.versions = append(store.versions,
			&foundrymodel.OntologyVersion{ID: "scoped", WorkspaceID: "ws-1", OntologyID: "ont-1", Version: 2, Format: foundrymodel.OntologyFormatAgentBundle,
				Definition: []byte(`{}`), DocumentSetIDs: &scope},
			&foundrymodel.OntologyVersion{ID: "legacy", WorkspaceID: "ws-1", OntologyID: "ont-1", Version: 3, Format: foundrymodel.OntologyFormatAgentBundle,
				Definition: []byte(`{}`)})
		got, err := s.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "scoped"})
		if err != nil || strings.Join(got.GetVersion().GetDocumentSetIds(), ",") != "set-a,set-b" {
			t.Fatalf("GetOntologyVersion = (%+v, %v)", got, err)
		}
		list, err := s.ListOntologyVersions(ctx, &foundryv1.ListOntologyVersionsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || len(list.GetVersions()) != 3 ||
			strings.Join(list.GetVersions()[1].GetDocumentSetIds(), ",") != "set-a,set-b" || len(list.GetVersions()[0].GetDocumentSetIds()) != 0 {
			t.Fatalf("ListOntologyVersions = (%+v, %v): a legacy version reads its ontology's sets, none here", list, err)
		}
	})
	// A version's subgraphs come from what was stored with it, never from
	// its definition: a read, a list (which has no definition) and the
	// current version each say them, and a version that declares none says
	// an empty list.
	t.Run("says each version's subgraphs", func(t *testing.T) {
		s, store := ontologyService(t)
		split := "split"
		store.ontologies["ont-1"].CurrentVersionID = &split
		store.versions = append(store.versions,
			&foundrymodel.OntologyVersion{ID: "whole", WorkspaceID: "ws-1", OntologyID: "ont-1", Version: 1, Format: foundrymodel.OntologyFormatAgentBundle,
				Definition: []byte(`{"ontology_toml":"[subgraphs.unstored]"}`), DocumentSetIDs: &[]string{}},
			&foundrymodel.OntologyVersion{ID: split, WorkspaceID: "ws-1", OntologyID: "ont-1", Version: 2, Format: foundrymodel.OntologyFormatAgentBundle,
				Definition: []byte(`{}`), DocumentSetIDs: &[]string{}, Subgraphs: []foundrymodel.OntologyVersionSubgraph{
					{Name: "billing", Description: "Plans, subscriptions and invoices.", Types: 3}, {Name: "core", Description: "Accounts.", Types: 5}}})
		const want = `[{"name":"billing","description":"Plans, subscriptions and invoices.","types":3},{"name":"core","description":"Accounts.","types":5}]`
		said := func(v *foundryv1.OntologyVersion) string {
			raw, err := protojson.Marshal(&foundryv1.OntologyVersion{Subgraphs: v.GetSubgraphs()})
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Subgraphs json.RawMessage `json:"subgraphs"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if out.Subgraphs == nil {
				return "[]"
			}
			if err := json.Compact(&compact, out.Subgraphs); err != nil {
				t.Fatal(err)
			}
			return compact.String()
		}
		got, err := s.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: split})
		if err != nil || said(got.GetVersion()) != want {
			t.Fatalf("GetOntologyVersion = (%s, %v), want %s", said(got.GetVersion()), err, want)
		}
		current, err := s.GetCurrentOntologyVersion(ctx, &foundryv1.GetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || said(current.GetVersion()) != want {
			t.Fatalf("GetCurrentOntologyVersion = (%s, %v), want %s", said(current.GetVersion()), err, want)
		}
		whole, err := s.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "whole"})
		if err != nil || len(whole.GetVersion().GetSubgraphs()) != 0 {
			t.Fatalf("a version stored with none says %v, %v: its definition is never read for them", whole.GetVersion().GetSubgraphs(), err)
		}
		list, err := s.ListOntologyVersions(ctx, &foundryv1.ListOntologyVersionsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || len(list.GetVersions()) != 2 || said(list.GetVersions()[0]) != want || list.GetVersions()[0].GetDefinition() != nil ||
			len(list.GetVersions()[1].GetSubgraphs()) != 0 {
			t.Fatalf("ListOntologyVersions = (%+v, %v)", list, err)
		}
	})
	// An entity on a table the workspace never synced cannot be saved.
	t.Run("rejects a version naming an unsynced table", func(t *testing.T) {
		s, store := ontologyService(t)
		_, err := s.CreateOntologyVersion(ctx, &foundryv1.CreateOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: definition(t, "invoices")})
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(status.Convert(err).Message(), "invoices") {
			t.Fatalf("CreateOntologyVersion error = %v", err)
		}
		if len(store.versions) != 0 {
			t.Fatalf("stored %d versions", len(store.versions))
		}
	})
	// Choosing the current version is a compare-and-set, and moving back is a rollback.
	t.Run("sets the current version only from the expected one", func(t *testing.T) {
		s, _ := ontologyService(t)
		create := func() string {
			resp, err := s.CreateOntologyVersion(ctx, &foundryv1.CreateOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: definition(t, "customers")})
			if err != nil {
				t.Fatal(err)
			}
			return resp.GetVersion().GetId()
		}
		first, second := create(), create()
		if _, err := s.SetCurrentOntologyVersion(ctx, &foundryv1.SetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: first}); err != nil {
			t.Fatal(err)
		}
		_, err := s.SetCurrentOntologyVersion(ctx, &foundryv1.SetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: second})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("stale SetCurrentOntologyVersion error = %v, want FailedPrecondition", err)
		}
		if _, err := s.SetCurrentOntologyVersion(ctx, &foundryv1.SetCurrentOntologyVersionRequest{
			WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: second, ExpectedCurrentVersionId: first,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetCurrentOntologyVersion(ctx, &foundryv1.SetCurrentOntologyVersionRequest{
			WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: first, ExpectedCurrentVersionId: second,
		}); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		current, err := s.GetCurrentOntologyVersion(ctx, &foundryv1.GetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || current.GetVersion().GetId() != first || !current.GetVersion().GetIsCurrent() {
			t.Fatalf("GetCurrentOntologyVersion = (%+v, %v)", current, err)
		}
		list, err := s.ListOntologyVersions(ctx, &foundryv1.ListOntologyVersionsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || len(list.GetVersions()) != 2 || list.GetVersions()[0].GetDefinition() != nil || !list.GetVersions()[1].GetIsCurrent() {
			t.Fatalf("ListOntologyVersions = (%+v, %v)", list, err)
		}
	})
	// Re-selecting the version that is already current is not a conflict.
	t.Run("treats choosing the current version again as done", func(t *testing.T) {
		s, _ := ontologyService(t)
		resp, err := s.CreateOntologyVersion(ctx, &foundryv1.CreateOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: definition(t, "customers")})
		if err != nil {
			t.Fatal(err)
		}
		id := resp.GetVersion().GetId()
		for range 2 {
			expected := ""
			if current, _ := s.GetCurrentOntologyVersion(ctx, &foundryv1.GetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"}); current.GetVersion() != nil {
				expected = current.GetVersion().GetId()
			}
			if _, err := s.SetCurrentOntologyVersion(ctx, &foundryv1.SetCurrentOntologyVersionRequest{
				WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: id, ExpectedCurrentVersionId: expected,
			}); err != nil {
				t.Fatal(err)
			}
		}
	})
	// Making a version current says what the store did with the current
	// load, in the contract's words: moved in place, or kept, with why and
	// what to do; each is counted. With nothing to say (no load, a load at
	// the version already, an ontology nobody split) the answer is as it
	// always was, and nothing is counted.
	t.Run("says what making a version current did with the current load", func(t *testing.T) {
		s, store := ontologyService(t)
		store.versions = append(store.versions,
			&foundrymodel.OntologyVersion{ID: "v-4", WorkspaceID: "ws-1", OntologyID: "ont-1", Version: 4, Format: foundrymodel.OntologyFormatAgentBundle,
				Definition: []byte(`{}`), DocumentSetIDs: &[]string{}},
			&foundrymodel.OntologyVersion{ID: "v-5", WorkspaceID: "ws-1", OntologyID: "ont-1", Version: 5, Format: foundrymodel.OntologyFormatAgentBundle,
				Definition: []byte(`{}`), DocumentSetIDs: &[]string{}})
		outcomes := []string{"moved", "moved_back", "kept_needs_load", "kept_busy"}
		counts := func() map[string]float64 {
			out := map[string]float64{}
			for _, o := range outcomes {
				out[o] = testutil.ToFloat64(loadMoves.WithLabelValues(o))
			}
			return out
		}
		// set makes v-5 current, from v-4, with the store answering move.
		set := func(move *foundrymodel.FoundryLoadMove) (*foundryv1.OntologyVersionResponse, string) {
			t.Helper()
			current := "v-4"
			store.ontologies["ont-1"].CurrentVersionID, store.move = &current, move
			before := counts()
			resp, err := s.SetCurrentOntologyVersion(ports.WithActor(ctx, person), &foundryv1.SetCurrentOntologyVersionRequest{
				WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: "v-5", ExpectedCurrentVersionId: "v-4"})
			if err != nil {
				t.Fatal(err)
			}
			if !resp.GetVersion().GetIsCurrent() || resp.GetVersion().GetId() != "v-5" {
				t.Fatalf("the version made current: %+v", resp.GetVersion())
			}
			if by := store.movedBy[len(store.movedBy)-1]; by == nil || *by != "user-1" {
				t.Fatalf("the store was told %v made it current", by)
			}
			counted := ""
			for o, was := range before {
				switch got := testutil.ToFloat64(loadMoves.WithLabelValues(o)) - was; {
				case got == 1 && counted == "":
					counted = o
				case got != 0:
					t.Fatalf("%s counted %v more", o, got)
				}
			}
			return resp, counted
		}
		at := func(outcome foundrymodel.FoundryLoadMoveOutcome) *foundrymodel.FoundryLoadMove {
			return &foundrymodel.FoundryLoadMove{LoadID: "load-1", FromVersionID: "v-4", FromVersion: 4, Outcome: outcome}
		}

		resp, counted := set(nil)
		if resp.GetLoadMove() != nil || counted != "" {
			t.Fatalf("nothing to say: %+v, counted %q", resp.GetLoadMove(), counted)
		}
		raw, err := protojson.MarshalOptions{EmitUnpopulated: true}.Marshal(resp)
		if err != nil || !bytes.Contains(bytes.ReplaceAll(raw, []byte(" "), nil), []byte(`"loadMove":null`)) {
			t.Fatalf("the gateway's answer with nothing to say: %s, %v", raw, err)
		}

		for name, tc := range map[string]struct {
			moved   foundrymodel.FoundryLoadMoved
			counted string
		}{
			"moved":      {foundrymodel.FoundryLoadMoved{MarkerVersion: 4}, "moved"},
			"moved back": {foundrymodel.FoundryLoadMoved{MarkerVersion: 5, Back: true}, "moved_back"},
		} {
			resp, counted := set(at(tc.moved))
			m := resp.GetLoadMove()
			if m.GetLoadId() != "load-1" || m.GetFromVersionId() != "v-4" || m.GetMoved() == nil || m.GetKept() != nil || counted != tc.counted {
				t.Fatalf("%s: %+v, counted %q", name, m, counted)
			}
			raw, err := protojson.Marshal(&foundryv1.OntologyVersionResponse{LoadMove: m})
			if err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, raw); err != nil || compact.String() != `{"loadMove":{"loadId":"load-1","fromVersionId":"v-4","moved":{}}}` {
				t.Fatalf("%s answers %s, %v", name, compact.String(), err)
			}
		}

		needsLoad, busy := foundryv1.FoundryLoadKeptReason_FOUNDRY_LOAD_KEPT_REASON_NEEDS_LOAD, foundryv1.FoundryLoadKeptReason_FOUNDRY_LOAD_KEPT_REASON_BUSY
		for _, tc := range []struct {
			kept    foundrymodel.FoundryLoadKept
			reason  foundryv1.FoundryLoadKeptReason
			message string
		}{
			{foundrymodel.FoundryLoadKept{Why: foundrymodel.FoundryLoadKeptDiffers, LoadStatus: foundrymodel.FoundryLoadReady}, needsLoad,
				"the current load is version 4, which differs from version 5 in more than its subgraphs: load version 5"},
			{foundrymodel.FoundryLoadKept{Why: foundrymodel.FoundryLoadKeptSources, LoadStatus: foundrymodel.FoundryLoadReady}, needsLoad,
				"version 5 reads other document sets or tables than the current load: load version 5"},
			{foundrymodel.FoundryLoadKept{Why: foundrymodel.FoundryLoadKeptNotServable, LoadStatus: foundrymodel.FoundryLoadWriting}, needsLoad,
				"the current load is writing: load version 5"},
			{foundrymodel.FoundryLoadKept{Why: foundrymodel.FoundryLoadKeptNotServable, LoadStatus: foundrymodel.FoundryLoadFailed}, needsLoad,
				"the current load is failed: load version 5"},
			{foundrymodel.FoundryLoadKept{Why: foundrymodel.FoundryLoadKeptMoveFailed, LoadStatus: foundrymodel.FoundryLoadReady}, needsLoad,
				"the current load's last move in place failed: load version 5"},
			{foundrymodel.FoundryLoadKept{Why: foundrymodel.FoundryLoadKeptMoving, LoadStatus: foundrymodel.FoundryLoadPartial}, busy,
				"the current load is moving to another version: make version 5 current again once it has"},
			{foundrymodel.FoundryLoadKept{Why: foundrymodel.FoundryLoadKeptReloading, LoadStatus: foundrymodel.FoundryLoadReady}, busy,
				"Kept the current load as it is: a subgraph reload of it is running"},
		} {
			resp, counted := set(at(tc.kept))
			m := resp.GetLoadMove()
			wantCounted := "kept_needs_load"
			if tc.reason == busy {
				wantCounted = "kept_busy"
			}
			if m.GetLoadId() != "load-1" || m.GetFromVersionId() != "v-4" || m.GetMoved() != nil || m.GetKept().GetReason() != tc.reason ||
				m.GetKept().GetMessage() != tc.message || counted != wantCounted {
				t.Fatalf("%s: %+v, counted %q, want %q", tc.kept.Why, m, counted, tc.message)
			}
		}

		// The version already current is handed to the store too: it is how
		// a load that fell behind is brought along.
		current := "v-5"
		store.ontologies["ont-1"].CurrentVersionID, store.move = &current, at(foundrymodel.FoundryLoadMoved{MarkerVersion: 4})
		calls := len(store.movedBy)
		again, err := s.SetCurrentOntologyVersion(ctx, &foundryv1.SetCurrentOntologyVersionRequest{
			WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: "v-5", ExpectedCurrentVersionId: "v-5"})
		if err != nil || again.GetLoadMove().GetMoved() == nil || len(store.movedBy) != calls+1 || store.movedBy[calls] != nil {
			t.Fatalf("the current version made current again: %+v, %v, %d calls", again.GetLoadMove(), err, len(store.movedBy)-calls)
		}
		// A stale tab is refused in today's words, and nothing is said or counted.
		before := counts()
		_, err = s.SetCurrentOntologyVersion(ctx, &foundryv1.SetCurrentOntologyVersionRequest{
			WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: "v-5", ExpectedCurrentVersionId: "v-4"})
		if status.Code(err) != codes.FailedPrecondition || status.Convert(err).Message() != "the current ontology changed since you loaded it; reload and try again" {
			t.Fatalf("a stale expected version: %v", err)
		}
		if !reflect.DeepEqual(counts(), before) {
			t.Fatalf("a refused call counted %v, was %v", counts(), before)
		}
	})
	// An agent draft is returned as the generator stored it, and says so, so the website renders either shape.
	t.Run("returns an agent draft as stored, with its format", func(t *testing.T) {
		s, store := ontologyService(t)
		manual, err := s.CreateOntologyVersion(ctx, &foundryv1.CreateOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: definition(t, "customers")})
		if err != nil {
			t.Fatal(err)
		}
		if manual.GetVersion().GetFormat() != foundryv1.OntologyFormat_ONTOLOGY_FORMAT_FOUNDRY_V1 {
			t.Fatalf("a hand-written version has format %v", manual.GetVersion().GetFormat())
		}
		draft := `{"format":"agent_bundle","status":"needs_input","ontology_toml":"version = \"draft\"\n","questions":[]}`
		store.versions = append(store.versions, &foundrymodel.OntologyVersion{
			ID: "agent-1", WorkspaceID: "ws-1", OntologyID: "ont-1", Version: 2, Format: foundrymodel.OntologyFormatAgentBundle, Source: foundrymodel.OntologySourceGenerated,
			Definition: []byte(draft), CreatedAt: time.Now(),
		})
		got, err := s.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "agent-1"})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := protojson.Marshal(got.GetVersion().GetDefinition())
		if err != nil {
			t.Fatal(err)
		}
		var want, have any
		_ = json.Unmarshal([]byte(draft), &want)
		_ = json.Unmarshal(raw, &have)
		if got.GetVersion().GetFormat() != foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE || !reflect.DeepEqual(want, have) {
			t.Fatalf("version = %+v, definition %s", got.GetVersion(), raw)
		}
		// It can be made current like any version.
		if _, err := s.SetCurrentOntologyVersion(ctx, &foundryv1.SetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", VersionId: "agent-1"}); err != nil {
			t.Fatal(err)
		}
		current, err := s.GetCurrentOntologyVersion(ctx, &foundryv1.GetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || current.GetVersion().GetFormat() != foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE {
			t.Fatalf("GetCurrentOntologyVersion = (%+v, %v)", current, err)
		}
		list, err := s.ListOntologyVersions(ctx, &foundryv1.ListOntologyVersionsRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if err != nil || list.GetVersions()[0].GetFormat() != foundryv1.OntologyFormat_ONTOLOGY_FORMAT_AGENT_BUNDLE ||
			list.GetVersions()[1].GetFormat() != foundryv1.OntologyFormat_ONTOLOGY_FORMAT_FOUNDRY_V1 {
			t.Fatalf("ListOntologyVersions = (%+v, %v)", list, err)
		}
	})
	// Agent drafts come from generations; editing one by hand isn't supported yet.
	t.Run("refuses to save an agent draft by hand", func(t *testing.T) {
		s, store := ontologyService(t)
		var def structpb.Struct
		if err := protojson.Unmarshal([]byte(`{"format":"agent_bundle","ontology_toml":""}`), &def); err != nil {
			t.Fatal(err)
		}
		_, err := s.CreateOntologyVersion(ctx, &foundryv1.CreateOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: &def})
		if status.Code(err) != codes.FailedPrecondition || len(store.versions) != 0 {
			t.Fatalf("CreateOntologyVersion error = %v, %d stored", err, len(store.versions))
		}
	})
	// A version belongs to its ontology: another workspace naming it, or another ontology, finds nothing.
	t.Run("does not find another ontology's version", func(t *testing.T) {
		s, _ := ontologyService(t)
		resp, err := s.CreateOntologyVersion(ctx, &foundryv1.CreateOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: definition(t, "customers")})
		if err != nil {
			t.Fatal(err)
		}
		for name, req := range map[string]*foundryv1.GetOntologyVersionRequest{
			"another workspace": {WorkspaceId: "ws-2", OntologyId: "ont-1", Id: resp.GetVersion().GetId()},
			"another ontology":  {WorkspaceId: "ws-2", OntologyId: "ont-2", Id: resp.GetVersion().GetId()},
			"no ontology":       {WorkspaceId: "ws-1", Id: resp.GetVersion().GetId()},
		} {
			_, err = s.GetOntologyVersion(ctx, req)
			if code := status.Code(err); code != codes.NotFound && code != codes.InvalidArgument {
				t.Fatalf("%s: GetOntologyVersion error = %v", name, err)
			}
		}
	})
	// A deleted ontology's versions are gone with it.
	t.Run("refuses a deleted ontology", func(t *testing.T) {
		s, store := ontologyService(t)
		now := time.Now()
		store.ontologies["ont-1"].DeletedAt = &now
		_, err := s.CreateOntologyVersion(ctx, &foundryv1.CreateOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Definition: definition(t, "customers")})
		if status.Code(err) != codes.NotFound {
			t.Fatalf("CreateOntologyVersion error = %v, want NotFound", err)
		}
		_, err = s.GetCurrentOntologyVersion(ctx, &foundryv1.GetCurrentOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
		if status.Code(err) != codes.NotFound {
			t.Fatalf("GetCurrentOntologyVersion error = %v, want NotFound", err)
		}
	})
}
