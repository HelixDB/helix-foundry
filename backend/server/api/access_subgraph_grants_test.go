package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/lru"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// The split ontology these tests grant is ont-1, its current load at
// ver-sg-a: core holds Account (conn-1's customers), billing, which uses
// core, Invoice (invoices), usage Event (events), and conn-1's payments,
// which writes Invoices and Accounts, is billing's and core's together.
var (
	sgInvoices = access.TableRef{ConnectorID: "conn-1", Table: "invoices"}
	sgEvents   = access.TableRef{ConnectorID: "conn-1", Table: "events"}
	sgPayments = access.TableRef{ConnectorID: "conn-1", Table: "payments"}
	sgTables   = []access.TableRef{stripeCustomers, sgInvoices, sgEvents, sgPayments}
	user7      = access.Principal{Kind: access.PrincipalUser, ID: "user-7"}
	teamSG     = access.Principal{Kind: access.PrincipalTeam, ID: "team-sg"}
)

// sgVersion is version id (number n) of ont-1 declaring subgraphs, each
// type in the subgraph homes names; bad stores ontology.toml that doesn't
// parse.
func sgVersion(t *testing.T, id string, n int, subgraphs []string, homes map[string]string, bad bool) *foundrymodel.OntologyVersion {
	t.Helper()
	var ontology strings.Builder
	for _, name := range subgraphs {
		fmt.Fprintf(&ontology, "[subgraphs.%s]\ndescription = %q\n", name, "The "+name+" subgraph.")
		switch name {
		case "core":
			ontology.WriteString("exports = [\"Account\"]\n")
		case "billing":
			if slices.Contains(subgraphs, "core") {
				ontology.WriteString("uses = [\"core\"]\n")
			}
		}
	}
	for _, typ := range []string{"Account", "Invoice", "Event"} {
		fmt.Fprintf(&ontology, "[types.%s]\nsubgraph = %q\ndescription = \"A %s.\"\nprops = { id = \"string\", name = \"string\" }\nkey = [\"id\"]\n",
			typ, homes[typ], strings.ToLower(typ))
	}
	if bad {
		ontology.WriteString("[types.Broken\n")
	}
	bind := func(mapping, table, typ string) string {
		return fmt.Sprintf("[mappings.%[1]s]\nsource = %[2]q\n[mappings.%[1]s.bind.it]\ntype = %[3]q\nprops = { name = \"name\" }\nmissing = \"create\"\n",
			mapping, engine.TableSourceID("conn-1", table), typ)
	}
	mappings := bind("customers", "customers", "Account") + bind("invoices", "invoices", "Invoice") + bind("events", "events", "Event") +
		bind("payers", "payments", "Account") + bind("payments", "payments", "Invoice")
	def, err := json.Marshal(engine.Definition{Format: "agent_bundle", OntologyTOML: ontology.String(), MappingsTOML: mappings})
	require.NoError(t, err)
	gen := "gen-sg"
	v := &foundrymodel.OntologyVersion{ID: id, Version: n, WorkspaceID: "ws-1", OntologyID: "ont-1", Format: foundrymodel.OntologyFormatAgentBundle,
		Definition: def, GenerationID: &gen}
	for _, name := range subgraphs {
		types := 0
		for _, home := range homes {
			if home == name {
				types++
			}
		}
		v.Subgraphs = append(v.Subgraphs, foundrymodel.OntologyVersionSubgraph{Name: name, Description: "The " + name + " subgraph.", Types: types})
	}
	return v
}

// sgService is an access service whose ont-1 is the split ontology above,
// with its other versions: ver-sg-b (usage gone, Event billing's),
// ver-sg-c (Invoice core's), ver-sg-bad (unreadable) and ver-sg-whole (no
// subgraphs). user-7 is a plain member, team-sg's member user-8 too, and
// splitting is on.
func sgService(t *testing.T) (*Service, *accessStore) {
	t.Helper()
	s, store := accessService(t)
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = true
	s.deps.People = accessPeople{"user-7": {Role: ports.RoleMember}, "user-8": {Role: ports.RoleMember}, "user-1": {Role: ports.RoleOwner, RawAccess: true}}
	store.teams = append(store.teams, foundrymodel.FoundryTeam{ID: "team-sg", WorkspaceID: "ws-1", Name: "Usage", MemberUserIDs: []string{"user-8"}})
	all := map[string]string{"Account": "core", "Invoice": "billing", "Event": "usage"}
	store.versions = append(store.versions,
		sgVersion(t, "ver-sg-a", 1, []string{"billing", "core", "usage"}, all, false),
		sgVersion(t, "ver-sg-b", 2, []string{"billing", "core"}, map[string]string{"Account": "core", "Invoice": "billing", "Event": "billing"}, false),
		sgVersion(t, "ver-sg-c", 3, []string{"billing", "core", "usage"}, map[string]string{"Account": "core", "Invoice": "core", "Event": "usage"}, false),
		sgVersion(t, "ver-sg-bad", 4, []string{"billing", "core", "usage"}, all, true),
		&foundrymodel.OntologyVersion{ID: "ver-sg-whole", Version: 5, WorkspaceID: "ws-1", OntologyID: "ont-1",
			Format: foundrymodel.OntologyFormatAgentBundle, Definition: json.RawMessage(`{"format":"agent_bundle"}`)})
	store.generations = append(store.generations, &foundrymodel.OntologyGeneration{ID: "gen-sg", OntologyID: "ont-1",
		Input: foundrymodel.OntologyGenerationInput{Tables: []foundrymodel.OntologyGenerationTable{
			{ConnectorID: "conn-1", Table: "customers"}, {ConnectorID: "conn-1", Table: "invoices"},
			{ConnectorID: "conn-1", Table: "events"}, {ConnectorID: "conn-1", Table: "payments"}}}})
	store.inputs["ont-1"] = foundrymodel.FoundryLoadInputs{LoadID: "load-1", VersionID: "ver-sg-a", Inputs: access.Inputs{Tables: sgTables}}
	for _, l := range store.loads {
		if l.ID == "load-1" {
			l.VersionID = "ver-sg-a"
		}
	}
	store.versionInputs = map[string]access.Inputs{}
	for _, v := range []string{"ver-sg-a", "ver-sg-b", "ver-sg-c", "ver-sg-bad", "ver-sg-whole"} {
		store.versionInputs[v] = access.Inputs{Tables: sgTables}
	}
	return s, store
}

func sgRefs(refs ...string) *foundryv1.FoundrySubgraphGrantList {
	out := &foundryv1.FoundrySubgraphGrantList{}
	for _, r := range refs {
		ontology, name, _ := strings.Cut(r, "/")
		out.Refs = append(out.Refs, &foundryv1.FoundrySubgraphRef{OntologyId: ontology, Subgraph: name})
	}
	return out
}

func sgSave(s *Service, p access.Principal, list *foundryv1.FoundrySubgraphGrantList, targets ...*foundryv1.FoundryAccessTarget) (*foundryv1.SetFoundryAccessGrantsResponse, error) {
	return s.SetFoundryAccessGrants(ports.WithActor(context.Background(), person), &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: "ws-1",
		Principal: principalToProto(p), Targets: targets, SubgraphGrants: list})
}

// sgHeld are the refs the store holds for p, as "ontology/subgraph".
func sgHeld(store *accessStore, p access.Principal) []string {
	var out []string
	for _, g := range store.subgraphGrants {
		if g.Principal == p {
			out = append(out, g.Ref.OntologyID+"/"+g.Ref.Subgraph)
		}
	}
	slices.Sort(out)
	return out
}

// A save that adds a subgraph is refused, saving nothing, for a malformed
// list, an ontology that isn't live, a subgraph the current load's version
// doesn't declare (or no current load), where granting subgraphs is off, and
// for one who can't be restricted; each with its code, reason and words.
func TestSubgraphGrantRefusals(t *testing.T) {
	many := make([]string, maxSubgraphGrantsPerPrincipal+1)
	for i := range many {
		many[i] = fmt.Sprintf("ont-1/s%d", i)
	}
	for _, tc := range []struct {
		name    string
		p       access.Principal
		list    *foundryv1.FoundrySubgraphGrantList
		off     bool
		code    codes.Code
		reason  string
		message string
	}{
		{"a name with capitals", user7, sgRefs("ont-1/Billing"), false, codes.InvalidArgument, "", subgraphNameWords},
		{"an empty name", user7, sgRefs("ont-1/"), false, codes.InvalidArgument, "", subgraphNameWords},
		{"over the cap", user7, sgRefs(many...), false, codes.InvalidArgument, "", subgraphCapWords},
		{"one subgraph twice", user7, sgRefs("ont-1/billing", "ont-1/billing"), false, codes.InvalidArgument, "", subgraphTwiceWords},
		{"no ontology", user7, sgRefs("/billing"), false, codes.InvalidArgument, "", subgraphOntologyWord},
		{"an ontology the workspace lacks", user7, sgRefs("ont-x/billing"), false, codes.NotFound, "", ontologyGoneWords},
		{"another workspace's ontology", user7, sgRefs("ont-other/billing"), false, codes.NotFound, "", ontologyGoneWords},
		{"a deleted ontology", user7, sgRefs("ont-gone/billing"), false, codes.NotFound, "", ontologyGoneWords},
		{"splitting off", user7, sgRefs("ont-1/billing"), true, codes.FailedPrecondition, "FOUNDRY_SUBGRAPH_SPLIT_OFF", subgraphSplitOff},
		{"a subgraph the load lacks", user7, sgRefs("ont-1/payroll"), false, codes.FailedPrecondition, "FOUNDRY_SUBGRAPH_NOT_LOADED",
			`the ontology's current load has no subgraph "payroll"`},
		{"an ontology with no current load", user7, sgRefs("ont-unloaded/billing"), false, codes.FailedPrecondition, "FOUNDRY_SUBGRAPH_NOT_LOADED",
			`the ontology's current load has no subgraph "billing"`},
		{"a load whose version declares none", user7, sgRefs("ont-3/billing"), false, codes.FailedPrecondition, "FOUNDRY_SUBGRAPH_NOT_LOADED",
			`the ontology's current load has no subgraph "billing"`},
		{"an owner", access.Principal{Kind: access.PrincipalUser, ID: "user-1"}, sgRefs("ont-1/billing"), false, codes.FailedPrecondition, "",
			"only a member can be restricted: owners and admins see everything"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, store := sgService(t)
			deleted := time.Now()
			store.ontologies["ont-gone"] = &foundrymodel.FoundryOntology{ID: "ont-gone", WorkspaceID: "ws-1", DeletedAt: &deleted}
			store.ontologies["ont-other"] = &foundrymodel.FoundryOntology{ID: "ont-other", WorkspaceID: "ws-2"}
			store.ontologies["ont-unloaded"] = &foundrymodel.FoundryOntology{ID: "ont-unloaded", WorkspaceID: "ws-1"}
			s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = !tc.off
			_, err := sgSave(s, tc.p, tc.list)
			assert.Equal(t, tc.code, status.Code(err), "%v", err)
			assert.Equal(t, tc.message, status.Convert(err).Message())
			assert.Equal(t, tc.reason, reason(err))
			assert.Empty(t, store.subgraphGrants, "nothing is saved")
			assert.Empty(t, store.restricted["ws-1"], "no one is restricted")
		})
	}
}

// A save names subgraph grants only when it carries the list: without it
// the rows stay; a grant held is never checked again, so it survives
// splitting being turned off and un-partitioning, while one added is; an
// empty list takes them all away, also with splitting off.
func TestSubgraphGrantSaves(t *testing.T) {
	s, store := sgService(t)
	ctx := ports.WithActor(context.Background(), person)
	got, err := sgSave(s, user7, sgRefs("ont-1/billing"))
	require.NoError(t, err)
	require.Len(t, got.GetSubgraphGrants(), 1)
	row := got.GetSubgraphGrants()[0]
	assert.Equal(t, "billing", row.GetSubgraph())
	assert.Equal(t, "ont-1", row.GetOntologyId())
	assert.Equal(t, foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE, row.GetState())
	assert.Equal(t, "user-1", row.GetCreatedByUserId())
	assert.Equal(t, []string{"user-7"}, store.restricted["ws-1"], "a subgraph grant restricts as a source grant does")
	assert.Empty(t, got.GetGrants())
	id := row.GetId()

	// Saved again with a source grant and no list, the row stays as it was.
	_, err = sgSave(s, user7, nil, &foundryv1.FoundryAccessTarget{Kind: foundryv1.FoundryAccessTarget_KIND_DOCUMENT_SET, DocumentSetId: "set-general"})
	require.NoError(t, err)
	assert.Equal(t, []string{"ont-1/billing"}, sgHeld(store, user7))
	assert.Equal(t, id, store.subgraphGrants[0].ID, "kept, not made again")

	// Splitting off: the held grant is saved again unchecked; a new one is refused.
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = false
	_, err = sgSave(s, user7, sgRefs("ont-1/billing"))
	require.NoError(t, err)
	_, err = sgSave(s, user7, sgRefs("ont-1/billing", "ont-1/core"))
	assert.Equal(t, "FOUNDRY_SUBGRAPH_SPLIT_OFF", reason(err))
	assert.Equal(t, []string{"ont-1/billing"}, sgHeld(store, user7))

	// Un-partitioned: the load's version declares none, the held grant gives
	// nothing and stays, listed as not in the version.
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = true
	store.inputs["ont-1"] = foundrymodel.FoundryLoadInputs{LoadID: "load-1", VersionID: "ver-sg-whole", Inputs: access.Inputs{Tables: sgTables}}
	got, err = sgSave(s, user7, sgRefs("ont-1/billing"))
	require.NoError(t, err)
	assert.Equal(t, foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION, got.GetSubgraphGrants()[0].GetState())
	_, err = sgSave(s, user7, sgRefs("ont-1/billing", "ont-1/core"))
	assert.Equal(t, "FOUNDRY_SUBGRAPH_NOT_LOADED", reason(err))

	// An empty list takes them away, whatever the flag.
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = false
	got, err = sgSave(s, user7, sgRefs())
	require.NoError(t, err)
	assert.Empty(t, got.GetSubgraphGrants())
	assert.Empty(t, sgHeld(store, user7))
	listed, err := s.ListFoundryAccess(ctx, &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.False(t, listed.GetSubgraphGrantsOn())
	assert.Empty(t, listed.GetSubgraphGrants())
}

// Only what's new confines a principal: one given raw access since its
// subgraph grant may still have grants taken away and keep the grant, but
// is given no new subgraph.
func TestSubgraphGrantsConfineOnlyWhatIsNew(t *testing.T) {
	s, store := sgService(t)
	_, err := sgSave(s, user7, sgRefs("ont-1/billing", "ont-1/core"),
		&foundryv1.FoundryAccessTarget{Kind: foundryv1.FoundryAccessTarget_KIND_DOCUMENT_SET, DocumentSetId: "set-general"})
	require.NoError(t, err)
	s.deps.People = accessPeople{"user-7": {Role: ports.RoleMember, RawAccess: true}}

	_, err = sgSave(s, user7, sgRefs("ont-1/billing"))
	require.NoError(t, err, "taking a source and a subgraph away is always allowed")
	assert.Equal(t, []string{"ont-1/billing"}, sgHeld(store, user7))
	_, err = sgSave(s, user7, sgRefs("ont-1/billing", "ont-1/usage"))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "outside Foundry")
	assert.Equal(t, []string{"ont-1/billing"}, sgHeld(store, user7))

	// A team holding a subgraph restricts its members, and one with raw access refuses it.
	s.deps.People = accessPeople{"user-8": {Role: ports.RoleMember}}
	_, err = sgSave(s, teamSG, sgRefs("ont-1/usage"))
	require.NoError(t, err)
	assert.Contains(t, store.restricted["ws-1"], "user-8")
	s.deps.People = accessPeople{"user-8": {Role: ports.RoleMember, RawAccess: true}}
	_, err = sgSave(s, teamSG, sgRefs("ont-1/usage", "ont-1/core"))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// grantRaceStore is the access store as another call leaves it between a
// save's checks and its transaction: race runs as the subgraph grants are
// written, and refuse is what writing them answers (nil to write them).
type grantRaceStore struct {
	*accessStore
	race   func()
	refuse error
}

func (r *grantRaceStore) WithTx(_ context.Context, fn func(foundrystore.Store) error) error {
	return fn(r)
}

func (r *grantRaceStore) SetFoundryAccessSubgraphGrants(ctx context.Context, ws string, p access.Principal, refs []foundrymodel.SubgraphRef, by *string) error {
	if r.race != nil {
		r.race()
	}
	if r.refuse != nil {
		return r.refuse
	}
	return r.accessStore.SetFoundryAccessSubgraphGrants(ctx, ws, p, refs, by)
}

// What moves between a save's checks and its write: an ontology deleted
// meanwhile is NOT_FOUND in the ontology's words, a connector granted that
// went in the connector's, and a version made current that lacks the
// subgraph leaves a grant that gives nothing until one declares it.
func TestSubgraphGrantRaces(t *testing.T) {
	t.Run("the ontology deleted", func(t *testing.T) {
		s, store := sgService(t)
		s.deps.DB = &grantRaceStore{accessStore: store, refuse: foundrystore.ErrOntologyNotFound}
		_, err := sgSave(s, user7, sgRefs("ont-1/billing"))
		assert.Equal(t, codes.NotFound, status.Code(err))
		assert.Equal(t, ontologyGoneWords, status.Convert(err).Message())
	})
	t.Run("a connector gone", func(t *testing.T) {
		s, _ := sgService(t)
		_, err := sgSave(s, user7, sgRefs("ont-1/billing"), &foundryv1.FoundryAccessTarget{Kind: foundryv1.FoundryAccessTarget_KIND_CONNECTOR, ConnectorId: "missing"})
		assert.Equal(t, codes.NotFound, status.Code(err))
		assert.Equal(t, "a connector or document set to grant is not in the workspace", status.Convert(err).Message())
	})
	t.Run("another version made current", func(t *testing.T) {
		s, store := sgService(t)
		s.deps.DB = &grantRaceStore{accessStore: store, race: func() {
			store.inputs["ont-1"] = foundrymodel.FoundryLoadInputs{LoadID: "load-1", VersionID: "ver-sg-b", Inputs: access.Inputs{Tables: sgTables}}
		}}
		got, err := sgSave(s, user7, sgRefs("ont-1/usage"))
		require.NoError(t, err)
		assert.Equal(t, foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION, got.GetSubgraphGrants()[0].GetState())
		targets, _, err := s.sourceReads(context.Background()).Targets(context.Background(), "ws-1", []access.Principal{user7})
		require.NoError(t, err)
		assert.Empty(t, targets, "it gives nothing")
	})
}

// Settings › Access reads every ontology's subgraphs in one read and a
// version's files only for a load whose version declares subgraphs, and an
// ontology deleted since its load was read is left out, not a failure.
func TestListFoundryAccessReads(t *testing.T) {
	s, store := sgService(t)
	ctx := ports.WithActor(context.Background(), person)
	listed := func() []string {
		t.Helper()
		got, err := s.ListFoundryAccess(ctx, &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		var out []string
		for _, o := range got.GetOntologies() {
			out = append(out, o.GetOntologyId())
		}
		return out
	}
	assert.Contains(t, listed(), "ont-3")
	assert.Equal(t, 1, store.splitsRead, "one read of every ontology's subgraphs")
	assert.Zero(t, store.versionReads["ver-3"], "ont-3's load's version declares none: its definition isn't read")
	assert.Equal(t, 1, store.liveSetsRead, "what is live, for ont-1's subgraphs, though no subgraph is granted")
	store.subgraphGrants = []foundrymodel.FoundryAccessSubgraphGrant{
		{ID: "sg-1", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}},
	}
	store.liveSetsRead = 0
	listed()
	assert.Equal(t, 1, store.liveSetsRead, "once for the grants and the ontologies together")
	store.subgraphGrants, store.liveSetsRead = nil, 0
	split := store.inputs["ont-1"]
	delete(store.inputs, "ont-1")
	listed()
	assert.Zero(t, store.liveSetsRead, "nothing split, nothing depends on it")
	store.inputs["ont-1"] = split
	gone := time.Now()
	store.ontologies["ont-3"].DeletedAt = &gone
	assert.NotContains(t, listed(), "ont-3")
}

// ListFoundryAccess lists every subgraph grant raw with its state, whether
// subgraphs may be granted, each principal holding only subgraph grants
// among the readers, and each ontology's subgraphs as a grant of each reads
// them: alone, with others, what it uses and how many types it has.
func TestListFoundryAccessSubgraphs(t *testing.T) {
	s, store := sgService(t)
	ctx := ports.WithActor(context.Background(), person)
	store.subgraphGrants = []foundrymodel.FoundryAccessSubgraphGrant{
		{ID: "sg-1", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}},
		{ID: "sg-2", WorkspaceID: "ws-1", Principal: teamSG, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "core"}},
		{ID: "sg-3", WorkspaceID: "ws-1", Principal: teamSG, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "usage"}},
		{ID: "sg-4", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-3", Subgraph: "core"}},
		{ID: "sg-5", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-unloaded", Subgraph: "core"}},
		{ID: "sg-6", WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalUser, ID: "user-6"},
			Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}},
		{ID: "sg-7", WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalUser, ID: "user-6"},
			Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "core"}},
		{ID: "sg-8", WorkspaceID: "ws-1", Principal: access.Principal{Kind: access.PrincipalUser, ID: "user-6"},
			Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "usage"}},
	}
	store.ontologies["ont-unloaded"] = &foundrymodel.FoundryOntology{ID: "ont-unloaded", WorkspaceID: "ws-1"}
	got, err := s.ListFoundryAccess(ctx, &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.True(t, got.GetSubgraphGrantsOn())
	states := map[string]foundryv1.FoundrySubgraphGrantState{}
	for _, g := range got.GetSubgraphGrants() {
		states[g.GetId()] = g.GetState()
	}
	assert.Equal(t, map[string]foundryv1.FoundrySubgraphGrantState{
		"sg-1": foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE,
		"sg-2": foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE,
		"sg-3": foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE,
		"sg-4": foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION,
		"sg-5": foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_NO_CURRENT_LOAD,
		"sg-6": foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE,
		"sg-7": foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE,
		"sg-8": foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE,
	}, states)

	var ont1 *foundryv1.FoundryOntologyAccess
	for _, o := range got.GetOntologies() {
		if o.GetOntologyId() == "ont-1" {
			ont1 = o
		}
		if o.GetOntologyId() == "ont-3" {
			assert.Empty(t, o.GetSubgraphs(), "a version that declares none")
		}
	}
	require.NotNil(t, ont1)
	ids := func(ps []*foundryv1.FoundryPrincipal) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.GetId())
		}
		return out
	}
	assert.ElementsMatch(t, []string{"cred-1", "user-6"}, ids(ont1.GetReaders()), "conn-1's grant, and every subgraph, read the whole load")
	assert.ElementsMatch(t, []string{"user-7", "team-sg"}, ids(ont1.GetPartialReaders()), "subgraph grants alone")
	require.Len(t, ont1.GetSubgraphs(), 3)
	byName := map[string]*foundryv1.FoundryOntologySubgraphAccess{}
	for _, sg := range ont1.GetSubgraphs() {
		byName[sg.GetName()] = sg
	}
	tables := func(ts []*foundryv1.FoundryAccessTarget) []string {
		var out []string
		for _, t := range ts {
			out = append(out, t.GetTable())
		}
		return out
	}
	assert.Equal(t, []string{"invoices"}, tables(byName["billing"].GetTargets()))
	assert.Equal(t, []string{"core"}, byName["billing"].GetUses())
	assert.Equal(t, "The billing subgraph.", byName["billing"].GetDescription())
	assert.Equal(t, []string{"Invoice"}, byName["billing"].GetTypes())
	assert.Equal(t, []string{"customers"}, tables(byName["core"].GetTargets()))
	assert.Equal(t, []string{"events"}, tables(byName["usage"].GetTargets()))
	require.Len(t, byName["billing"].GetShared(), 1)
	shared := byName["billing"].GetShared()[0]
	assert.Equal(t, "payments", shared.GetTarget().GetTable())
	assert.Equal(t, []string{"billing", "core"}, shared.GetSubgraphs())
	assert.Equal(t, shared.GetSubgraphs(), byName["core"].GetShared()[0].GetSubgraphs())
	assert.Empty(t, byName["usage"].GetShared())
	assert.False(t, ont1.GetEnrichesPeople())
	assert.Nil(t, ont1.SplitVersion, "no version is current apart from the load's")

	// The current version declares subgraphs and the load is still at another.
	current := "ver-sg-c"
	store.ontologies["ont-1"].CurrentVersionID = &current
	got, err = s.ListFoundryAccess(ctx, &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	for _, o := range got.GetOntologies() {
		if o.GetOntologyId() == "ont-1" {
			assert.Equal(t, "v3", o.GetSplitVersion())
		}
	}
	current = "ver-sg-whole"
	got, err = s.ListFoundryAccess(ctx, &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	for _, o := range got.GetOntologies() {
		if o.GetOntologyId() == "ont-1" {
			assert.Nil(t, o.SplitVersion, "a current version that declares none")
		}
	}

	// An unreadable load's version lists no subgraphs, and its grants say so.
	store.ontologies["ont-1"].CurrentVersionID = nil
	store.inputs["ont-1"] = foundrymodel.FoundryLoadInputs{LoadID: "load-1", VersionID: "ver-sg-bad", Inputs: access.Inputs{Tables: sgTables}}
	got, err = s.ListFoundryAccess(ctx, &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	for _, o := range got.GetOntologies() {
		if o.GetOntologyId() == "ont-1" {
			assert.Empty(t, o.GetSubgraphs())
			assert.NotContains(t, ids(o.GetReaders()), "user-6")
		}
	}
	for _, g := range got.GetSubgraphGrants() {
		if g.GetId() == "sg-1" {
			assert.Equal(t, foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_UNREADABLE, g.GetState())
		}
	}
}

// A preview tells a change's losses by subgraph and its gains: a version
// that drops a subgraph stops its grants, one that moves a table between
// subgraphs gives it to the new one's holders, workspace-wide, and takes it
// from the old one's in every ontology reading it.
func TestPreviewSubgraphChanges(t *testing.T) {
	type loss struct {
		who, ontology, subgraph string
		keepsPart               bool
	}
	type gain struct{ who, subgraph, added string }
	preview := func(t *testing.T, s *Service, change *foundryv1.FoundryAccessChange) ([]loss, []gain) {
		t.Helper()
		got, err := s.PreviewFoundryAccessChange(ports.WithActor(context.Background(), person),
			&foundryv1.PreviewFoundryAccessChangeRequest{WorkspaceId: "ws-1", Change: change})
		require.NoError(t, err)
		var losses []loss
		for _, l := range got.GetLosses() {
			losses = append(losses, loss{l.GetPrincipal().GetId(), l.GetOntologyId(), l.GetSubgraph().GetSubgraph(), l.GetKeepsPart()})
		}
		var gains []gain
		for _, g := range got.GetGains() {
			var added []string
			for _, t := range g.GetAdded() {
				added = append(added, t.GetTable())
			}
			gains = append(gains, gain{g.GetPrincipal().GetId(), g.GetSubgraph().GetSubgraph(), strings.Join(added, ",")})
		}
		return losses, gains
	}
	load := func(version string) *foundryv1.FoundryAccessChange {
		return &foundryv1.FoundryAccessChange{Change: &foundryv1.FoundryAccessChange_LoadVersion_{
			LoadVersion: &foundryv1.FoundryAccessChange_LoadVersion{OntologyId: "ont-1", VersionId: version}}}
	}
	setup := func(t *testing.T) *Service {
		s, store := sgService(t)
		store.grants = nil
		store.subgraphGrants = []foundrymodel.FoundryAccessSubgraphGrant{
			{ID: "sg-1", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}},
			{ID: "sg-2", WorkspaceID: "ws-1", Principal: teamSG, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "core"}},
			{ID: "sg-3", WorkspaceID: "ws-1", Principal: teamSG, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "usage"}},
		}
		// Payroll reads the invoices too, which billing's grant gives user-7.
		store.inputs["ont-3"] = foundrymodel.FoundryLoadInputs{LoadID: "load-3", VersionID: "ver-3",
			Inputs: access.Inputs{Tables: []access.TableRef{sgInvoices, pgPeople}}}
		return s
	}

	t.Run("a version without usage, its events billing's", func(t *testing.T) {
		losses, gains := preview(t, setup(t), load("ver-sg-b"))
		assert.Equal(t, []loss{{"team-sg", "ont-1", "usage", true}}, losses)
		assert.Equal(t, []gain{{"user-7", "billing", "events"}}, gains)
	})
	t.Run("a version moving invoices to core", func(t *testing.T) {
		losses, gains := preview(t, setup(t), load("ver-sg-c"))
		assert.Equal(t, []loss{{"user-7", "ont-1", "", false}, {"user-7", "ont-3", "", false}}, losses,
			"user-7 stops reading the invoices, also where Payroll reads them")
		assert.Equal(t, []gain{{"team-sg", "core", "invoices,payments"}}, gains, "payments is core's alone now too")
	})
	t.Run("a version whose subgraphs can't be read", func(t *testing.T) {
		losses, gains := preview(t, setup(t), load("ver-sg-bad"))
		assert.Contains(t, losses, loss{"user-7", "ont-1", "billing", false})
		assert.Contains(t, losses, loss{"team-sg", "ont-1", "core", false})
		assert.Contains(t, losses, loss{"team-sg", "ont-1", "usage", false})
		assert.Empty(t, gains)
	})
	t.Run("the same version", func(t *testing.T) {
		losses, gains := preview(t, setup(t), load("ver-sg-a"))
		assert.Empty(t, losses)
		assert.Empty(t, gains)
	})
	t.Run("deleting the connector every subgraph reads", func(t *testing.T) {
		losses, gains := preview(t, setup(t), &foundryv1.FoundryAccessChange{Change: &foundryv1.FoundryAccessChange_DeleteConnector{DeleteConnector: "conn-1"}})
		assert.ElementsMatch(t, []loss{{"user-7", "ont-1", "", false}, {"team-sg", "ont-1", "", false}, {"user-7", "ont-3", "", false}}, losses)
		assert.Empty(t, gains)
	})
}

// Moving a table file a subgraph maps moves what its grants give with it:
// billing's grantee gains the set the file goes to, and the preview says so.
func TestPreviewMovingASubgraphsTableFile(t *testing.T) {
	s, store := sgService(t)
	def, err := json.Marshal(engine.Definition{Format: "agent_bundle", OntologyTOML: `
[subgraphs.core]
description = "Accounts."
[subgraphs.billing]
description = "Invoices."
[types.Account]
subgraph = "core"
description = "A customer."
props = { id = "string", name = "string" }
key = ["id"]
[types.Invoice]
subgraph = "billing"
description = "A bill."
props = { id = "string", total = "float" }
key = ["id"]
`, MappingsTOML: fmt.Sprintf(`
[mappings.customers]
source = %q
[mappings.customers.bind.account]
type = "Account"
props = { name = "name" }
missing = "create"
[mappings.orders]
source = "doc-orders"
[mappings.orders.bind.invoice]
type = "Invoice"
props = { total = "total" }
missing = "create"
`, engine.TableSourceID("conn-1", "customers"))})
	require.NoError(t, err)
	gen := "gen-sg-file"
	store.versions = append(store.versions, &foundrymodel.OntologyVersion{ID: "ver-sg-file", Version: 6, WorkspaceID: "ws-1", OntologyID: "ont-1",
		Format: foundrymodel.OntologyFormatAgentBundle, Definition: def, GenerationID: &gen,
		Subgraphs: []foundrymodel.OntologyVersionSubgraph{{Name: "billing"}, {Name: "core"}}})
	store.generations = append(store.generations, &foundrymodel.OntologyGeneration{ID: gen, OntologyID: "ont-1",
		Input: foundrymodel.OntologyGenerationInput{Tables: []foundrymodel.OntologyGenerationTable{{ConnectorID: "conn-1", Table: "customers"}},
			Documents: []foundrymodel.OntologyGenerationDocument{{ID: "doc-orders", SetID: "set-orders"}}}})
	store.inputs["ont-1"] = foundrymodel.FoundryLoadInputs{LoadID: "load-1", VersionID: "ver-sg-file",
		Inputs: access.Inputs{Tables: []access.TableRef{stripeCustomers}, Sets: []access.SetRef{{SetID: "set-orders"}}}}
	store.documents = append(store.documents, &foundrymodel.FoundryDocument{ID: "doc-orders", WorkspaceID: "ws-1", SetID: "set-orders",
		Name: "orders.csv", MediaType: foundrymodel.FoundryMediaCSV})
	store.sets = append(store.sets, &foundrymodel.FoundryDocumentSet{ID: "set-orders", WorkspaceID: "ws-1", Name: "Orders"},
		&foundrymodel.FoundryDocumentSet{ID: "set-hr", WorkspaceID: "ws-1", Name: "HR"})
	store.holding = map[string][]string{"doc-orders": {"ont-1"}}
	store.grants = nil
	store.subgraphGrants = []foundrymodel.FoundryAccessSubgraphGrant{
		{ID: "sg-1", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}}}

	got, err := s.PreviewFoundryAccessChange(ports.WithActor(context.Background(), person), &foundryv1.PreviewFoundryAccessChangeRequest{
		WorkspaceId: "ws-1", Change: &foundryv1.FoundryAccessChange{Change: &foundryv1.FoundryAccessChange_MoveDocument_{
			MoveDocument: &foundryv1.FoundryAccessChange_MoveDocument{DocumentId: "doc-orders", DocumentSetId: "set-hr"}}}})
	require.NoError(t, err)
	assert.Empty(t, got.GetLosses(), "billing's grantee still reads the file, in its new set")
	require.Len(t, got.GetGains(), 1)
	gain := got.GetGains()[0]
	assert.Equal(t, "user-7", gain.GetPrincipal().GetId())
	assert.Equal(t, "billing", gain.GetSubgraph().GetSubgraph())
	require.Len(t, gain.GetAdded(), 1)
	assert.Equal(t, "set-hr", gain.GetAdded()[0].GetDocumentSetId())
}

// A grantee holding part of a load is told only of the subgraphs its own
// and its teams' grants give (D10), by the ontology and its version alike,
// picks among those, and hears the same words for one withheld and one
// that doesn't exist (D21).
func TestSubgraphGranteeIsToldItsSubgraphs(t *testing.T) {
	s, store := sgService(t)
	s.deps.FoundryRead = &fakeFoundryRead{result: `{"asked_at":"2026-10-30","results":[{"ok":{"kind":"view","ontology_toml":"[subgraphs.billing]\n[subgraphs.usage]\n","mappings_toml":"","partial":["Account"]}}]}`}
	store.restricted["ws-1"] = []string{"user-7"}
	store.holdings = map[string]access.Holdings{"load-1": {Tables: sgTables}}
	store.subgraphGrants = []foundrymodel.FoundryAccessSubgraphGrant{
		{ID: "sg-1", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}},
		{ID: "sg-2", WorkspaceID: "ws-1", Principal: teamSG, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "usage"}},
	}
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	ctx := as(ports.Actor{Source: ports.SourceUser, UserID: "user-7", WorkspaceID: "ws-1"})
	names := func(sgs []*foundryv1.OntologyVersionSubgraph) []string {
		var out []string
		for _, sg := range sgs {
			out = append(out, sg.GetName())
		}
		return out
	}

	one, err := client.GetFoundryOntology(ctx, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
	require.NoError(t, err)
	assert.True(t, one.GetOntology().GetPartialAccess())
	assert.Equal(t, []string{"billing"}, names(one.GetOntology().GetSubgraphs()))
	version, err := client.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "ver-sg-a"})
	require.NoError(t, err)
	assert.Equal(t, []string{"billing"}, names(version.GetVersion().GetSubgraphs()))

	pick := func(token string, subgraphs ...string) error {
		_, err := client.AskFoundryQuestion(ctx, &foundryv1.AskFoundryQuestionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Question: "Who pays?",
			ClientToken: token, Scope: &foundryv1.FoundryQuestionScope{
				Mode: &foundryv1.FoundryQuestionScope_Pick_{Pick: &foundryv1.FoundryQuestionScope_Pick{Subgraphs: subgraphs}}}})
		return err
	}
	require.NoError(t, pick("pick-billing", "billing"))
	for _, name := range []string{"core", "nothing"} {
		err := pick("pick-"+name, "billing", name)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		assert.Equal(t, "scope.pick names `"+name+"`, which is not a subgraph of this ontology you can read", status.Convert(err).Message())
	}

	// Joining the team tells it of usage too, and its grant shows as the team's.
	store.teams[len(store.teams)-1].MemberUserIDs = append(store.teams[len(store.teams)-1].MemberUserIDs, "user-7")
	one, err = client.GetFoundryOntology(ctx, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
	require.NoError(t, err)
	assert.Equal(t, []string{"billing", "usage"}, names(one.GetOntology().GetSubgraphs()))
	mine, err := client.GetMyFoundryAccess(ctx, &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	require.Len(t, mine.GetSubgraphGrants(), 2)
	held := map[string]string{}
	for _, g := range mine.GetSubgraphGrants() {
		held[g.GetSubgraph()] = g.GetPrincipal().GetId()
	}
	assert.Equal(t, map[string]string{"billing": "user-7", "usage": "team-sg"}, held)

	// Source grants alone tell of none; picking is then refused as before.
	store.subgraphGrants = nil
	store.grants = append(store.grants, foundrymodel.FoundryAccessGrant{ID: "g-7", WorkspaceID: "ws-1", Principal: user7,
		Target: access.TableTarget("conn-1", "invoices")})
	one, err = client.GetFoundryOntology(ctx, &foundryv1.GetFoundryOntologyRequest{WorkspaceId: "ws-1", OntologyId: "ont-1"})
	require.NoError(t, err)
	assert.Empty(t, one.GetOntology().GetSubgraphs())
	err = pick("pick-sources", "billing")
	assert.Equal(t, "you can ask about every subgraph you can read, or all of them; picking isn't offered with partial access",
		status.Convert(err).Message())

	// Splitting off refuses any pick first.
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = false
	err = pick("pick-off", "nothing")
	assert.Equal(t, "choosing subgraphs isn't on for this workspace", status.Convert(err).Message())
}

// A grantee holding part of a load whose grants tell it of no subgraph
// (source grants alone, D10) has the agent read the version whole, its
// subgraphs taken out: its version's projection and its own reads are sent
// an ontology.toml that names none, so neither the projected file nor any
// read's answer can name one. Told of one, it reads the version as stored.
func TestSourceGranteeReadsTheVersionWhole(t *testing.T) {
	s, store := sgService(t)
	// The agent's projection, whatever it was sent.
	const projected = "[types.Invoice]\n"
	read := &fakeFoundryRead{result: `{"asked_at":"2026-10-30","results":[{"ok":{"kind":"view","ontology_toml":` + strconv.Quote(projected) + `,"mappings_toml":"","partial":["Invoice"]}}]}`}
	s.deps.FoundryRead = read
	store.restricted["ws-1"] = []string{"user-7"}
	store.holdings = map[string]access.Holdings{"load-1": {Tables: sgTables}}
	store.subgraphGrants = nil
	store.grants = append(store.grants, foundrymodel.FoundryAccessGrant{ID: "g-7", WorkspaceID: "ws-1", Principal: user7,
		Target: access.TableTarget("conn-1", "invoices")})
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	ctx := as(ports.Actor{Source: ports.SourceUser, UserID: "user-7", WorkspaceID: "ws-1"})
	var stored engine.Definition
	for _, v := range store.versions {
		if v.ID == "ver-sg-a" {
			require.NoError(t, json.Unmarshal(v.Definition, &stored))
		}
	}
	require.Contains(t, stored.OntologyTOML, "[subgraphs.billing]")
	// sent is the ontology.toml of every read the agent was sent since the last.
	sent := func(t *testing.T) []string {
		t.Helper()
		version, err := client.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "ver-sg-a"})
		require.NoError(t, err)
		assert.Equal(t, projected, version.GetVersion().GetDefinition().GetFields()["ontology_toml"].GetStringValue())
		_, err = client.ReadFoundryGraph(ctx, &foundryv1.ReadFoundryGraphRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", LoadId: "load-1",
			ReadsJson: `[{"entity":{"type":"Invoice","id":"i-1"}}]`})
		require.NoError(t, err)
		var out []string
		for _, r := range read.requests {
			out = append(out, r.GetOntologyToml())
		}
		read.requests = nil
		return out
	}

	whole := sent(t)
	require.Len(t, whole, 2, "the version's view, then the read")
	for _, toml := range whole {
		assert.NotContains(t, toml, "subgraph")
		for _, kept := range []string{"[types.Account]", "[types.Invoice]", "[types.Event]", `description = "A invoice."`} {
			assert.Contains(t, toml, kept)
		}
	}
	members, err := engine.ReadSubgraphMembers(engine.Definition{OntologyTOML: whole[0], MappingsTOML: stored.MappingsTOML})
	require.NoError(t, err)
	assert.Nil(t, members, "the agent reads it whole")

	// Told of billing, it reads the version split, as stored.
	store.subgraphGrants = []foundrymodel.FoundryAccessSubgraphGrant{
		{ID: "sg-1", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}}}
	assert.Equal(t, []string{stored.OntologyTOML, stored.OntologyTOML}, sent(t))
}

// A grantee told of billing alone (its grant) that also holds core's table
// through a grant of that source is sent with every read, its version's view
// and its own, the subgraphs it is told of (Visibility.Subgraphs, contract
// 4.50.0): the agent then names no other, reading the version whole where
// what it holds shows core. Its version answer lists billing alone, and
// none once the view is whole.
// Told of none, no read is sent a list: it is sent the version whole. The
// version is read for the first read alone; what each is told of, every time.
func TestSubgraphGranteeReadsAreToldItsSubgraphs(t *testing.T) {
	s, store := sgService(t)
	s.definitions = lru.New(keptDefinitionBytes, readDefinition.size)
	view := func(ontologyTOML string) string {
		return `{"asked_at":"2026-10-30","results":[{"ok":{"kind":"view","ontology_toml":` + strconv.Quote(ontologyTOML) + `,"mappings_toml":"","partial":["Invoice"]}}]}`
	}
	split := "[subgraphs.billing]\ndescription = \"Invoices.\"\n[types.Invoice]\nsubgraph = \"billing\"\n"
	read := &fakeFoundryRead{result: view(split)}
	s.deps.FoundryRead = read
	store.restricted["ws-1"] = []string{"user-7"}
	store.holdings = map[string]access.Holdings{"load-1": {Tables: sgTables}}
	store.grants = append(store.grants, foundrymodel.FoundryAccessGrant{ID: "g-7", WorkspaceID: "ws-1", Principal: user7,
		Target: access.TableTarget("conn-1", "customers")})
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	ctx := as(ports.Actor{Source: ports.SourceUser, UserID: "user-7", WorkspaceID: "ws-1"})
	// told is the subgraphs every read the agent was sent since the last was
	// told of, and the version answer's subgraphs.
	told := func(t *testing.T) ([][]string, []string) {
		t.Helper()
		version, err := client.GetOntologyVersion(ctx, &foundryv1.GetOntologyVersionRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", Id: "ver-sg-a"})
		require.NoError(t, err)
		_, err = client.ReadFoundryGraph(ctx, &foundryv1.ReadFoundryGraphRequest{WorkspaceId: "ws-1", OntologyId: "ont-1", LoadId: "load-1",
			ReadsJson: `[{"entity":{"type":"Invoice","id":"i-1"}}]`})
		require.NoError(t, err)
		var out [][]string
		for _, r := range read.requests {
			var v map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(r.GetVisibilityJson()), &v))
			var names []string
			if raw, ok := v["subgraphs"]; ok {
				require.NoError(t, json.Unmarshal(raw, &names))
				require.NotEmpty(t, names, "never sent empty")
			}
			out = append(out, names)
		}
		read.requests = nil
		var listed []string
		for _, sg := range version.GetVersion().GetSubgraphs() {
			listed = append(listed, sg.GetName())
		}
		return out, listed
	}

	store.subgraphGrants = []foundrymodel.FoundryAccessSubgraphGrant{
		{ID: "sg-1", WorkspaceID: "ws-1", Principal: user7, Ref: foundrymodel.SubgraphRef{OntologyID: "ont-1", Subgraph: "billing"}}}
	reads, listed := told(t)
	assert.Equal(t, [][]string{{"billing"}, {"billing"}}, reads, "the version's view, then the read")
	assert.Equal(t, []string{"billing"}, listed)

	// What it holds showed core too, so the agent viewed the version whole:
	// the answer names no subgraph, nor offers billing to pick.
	read.result = view("[types.Invoice]\n[types.Contract]\n")
	reads, listed = told(t)
	assert.Equal(t, [][]string{{"billing"}, {"billing"}}, reads)
	assert.Empty(t, listed)

	read.result = view(split)
	store.subgraphGrants = nil
	reads, listed = told(t)
	assert.Equal(t, [][]string{nil, nil}, reads)
	assert.Empty(t, listed)
}

// A save's audit event says the subgraph grants changed when the save
// names them, never which.
func TestSubgraphGrantsAudit(t *testing.T) {
	e := entries()[foundryv1.FoundryService_SetFoundryAccessGrants_FullMethodName]
	req := &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: "ws-1", Principal: principalToProto(user7), SubgraphGrants: sgRefs("ont-1/payroll")}
	ev := e.event(audit.User{ID: "user-1", Source: audit.UserApp}, req.ProtoReflect())
	assert.Equal(t, []string{"subgraph_grants"}, ev.Details.Changed)
	assert.NotContains(t, fmt.Sprint(ev), "payroll")
	req.SubgraphGrants = nil
	ev = e.event(audit.User{ID: "user-1", Source: audit.UserApp}, req.ProtoReflect())
	assert.Empty(t, ev.Details.Changed)
}
