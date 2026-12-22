package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/ports"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// memberSplit is a workspace on the test MySQL server whose ontology's
// current load is at a version split into core (Account, from customers)
// and billing (Invoice, from invoices); payments writes an Account and an
// Invoice, so core and billing claim it together.
type memberSplit struct {
	db                   foundrystore.Store
	ws, ontology, loadID string
	conn                 string
}

func newMemberSplit(t *testing.T) memberSplit {
	t.Helper()
	db, st := auditTxStore(t)
	ctx := context.Background()
	m := memberSplit{db: st, ws: id.New(), conn: id.New()}
	_, err := db.Exec(`INSERT INTO workspaces (id) VALUES (?)`, m.ws)
	require.NoError(t, err)
	o := &foundrymodel.FoundryOntology{ID: id.New(), WorkspaceID: m.ws, Name: "Split", ProjectID: id.New(), TenantID: id.New(), ClientToken: id.New()}
	require.NoError(t, st.CreateFoundryOntology(ctx, o))
	m.ontology = o.ID

	tables := []string{"customers", "invoices", "payments"}
	gen := &foundrymodel.OntologyGeneration{ID: id.New(), WorkspaceID: m.ws, OntologyID: o.ID}
	for _, table := range tables {
		gen.Input.Tables = append(gen.Input.Tables, foundrymodel.OntologyGenerationTable{ConnectorID: m.conn, Table: table, SyncID: id.New()})
	}
	require.NoError(t, st.EnqueueOntologyGeneration(ctx, gen, 10))
	bind := func(mapping, table, typ string) string {
		return fmt.Sprintf("[mappings.%[1]s]\nsource = %[2]q\n[mappings.%[1]s.bind.it]\ntype = %[3]q\nprops = { name = \"name\" }\nmissing = \"create\"\n",
			mapping, ontologyagent.TableSourceID(m.conn, table), typ)
	}
	def, err := json.Marshal(ontologyagent.Definition{Format: "agent_bundle", Status: ontologyagent.StatusDone, OntologyTOML: `
[subgraphs.core]
description = "Accounts."
exports = ["Account"]
[subgraphs.billing]
description = "Invoices."
uses = ["core"]
[types.Account]
subgraph = "core"
description = "A customer."
props = { id = "string", name = "string" }
key = ["id"]
[types.Invoice]
subgraph = "billing"
description = "A bill."
props = { id = "string", name = "string" }
key = ["id"]
`, MappingsTOML: bind("customers", "customers", "Account") + bind("invoices", "invoices", "Invoice") +
		bind("payers", "payments", "Account") + bind("payments", "payments", "Invoice")})
	require.NoError(t, err)
	v := &foundrymodel.OntologyVersion{ID: id.New(), WorkspaceID: m.ws, OntologyID: o.ID, Source: foundrymodel.OntologySourceGenerated,
		Format: foundrymodel.OntologyFormatAgentBundle, GenerationID: &gen.ID, Definition: def, DocumentSetIDs: &[]string{},
		Subgraphs: []foundrymodel.OntologyVersionSubgraph{{Name: "billing", Types: 1}, {Name: "core", Types: 1}}}
	require.NoError(t, st.CreateOntologyVersion(ctx, v))
	// A load of it that finished ready and is current, as a load job leaves it.
	m.loadID = id.New()
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO foundry_loads (id, workspace_id, ontology_id, version_id, status, origin, finished_at) VALUES (?, ?, ?, ?, 'ready', 'user', NOW(6))`,
			[]any{m.loadID, m.ws, o.ID, v.ID}},
		{`INSERT INTO foundry_load_access (load_id) VALUES (?)`, []any{m.loadID}},
		{`UPDATE foundry_ontologies SET current_load_id=?, current_version_id=? WHERE id=?`, []any{m.loadID, v.ID, o.ID}},
	} {
		_, err := db.Exec(stmt.query, stmt.args...)
		require.NoError(t, err, stmt.query)
	}
	return m
}

func (m memberSplit) table(table string) access.Target { return access.TableTarget(m.conn, table) }

// memberPeople are the members of any workspace, by user: the store's
// workspaces have ids of their own.
type memberPeople map[string]ports.Member

func (memberPeople) MayManageAI(context.Context, string, string) bool    { return false }
func (memberPeople) DisplayName(context.Context, string) (string, error) { return "", nil }
func (p memberPeople) Member(_ context.Context, _, userID string) (ports.Member, error) {
	return p[userID], nil
}

// failingSubgraphTx is the store whose transactions fail right after they
// write a save's subgraph grants (and the restriction they bring), as any
// later failure of the save's transaction would.
type failingSubgraphTx struct{ foundrystore.Store }

var errAfterSubgraphGrants = errors.New("the transaction failed after the subgraph grants")

func (f failingSubgraphTx) WithTx(ctx context.Context, fn func(foundrystore.Store) error) error {
	return f.Store.WithTx(ctx, func(tx foundrystore.Store) error { return fn(failingSubgraphTxStore{tx}) })
}

type failingSubgraphTxStore struct{ foundrystore.Store }

func (f failingSubgraphTxStore) SetFoundryAccessSubgraphGrants(ctx context.Context, ws string, p access.Principal, refs []foundrymodel.SubgraphRef, by *string) error {
	if err := f.Store.SetFoundryAccessSubgraphGrants(ctx, ws, p, refs, by); err != nil {
		return err
	}
	return errAfterSubgraphGrants
}

// A restricted member (a user, not a key) granted a subgraph, end to end on
// the store (the test MySQL server) and served as a host serves the API:
// the grant and the restriction it brings are written in the save's one
// transaction; the member then reads only what billing gives (invoices, not
// core's customers, nor payments, which core claims too) through its
// access, its reads, Founder and the Analyst, and is told of billing alone;
// a team's grant of core restricts the team's members and reaches the
// member once on it;
// taking the grants away leaves the member restricted, reading nothing, until
// the restriction is lifted; and a member with raw access is given nothing,
// on their own or through a team.
func TestASubgraphMemberOnTheStore(t *testing.T) {
	ctx := context.Background()
	m := newMemberSplit(t)
	const owner, ada, bea, cy, raw = "user-1", "user-ada", "user-bea", "user-cy", "user-raw"
	s, _ := accessService(t)
	s.deps.DB = m.db
	s.deps.Cfg.Foundry.Ontology.SplitSubgraphs = true
	s.deps.Cfg.Foundry.Agent.Enabled = true
	s.deps.People = memberPeople{owner: {Role: ports.RoleOwner, RawAccess: true}, ada: {Role: ports.RoleMember}, bea: {Role: ports.RoleMember},
		cy: {Role: ports.RoleMember}, raw: {Role: ports.RoleMember, RawAccess: true}}
	read := &fakeFoundryRead{result: `{"asked_at":"2026-10-30","results":[{"ok":{"kind":"view","ontology_toml":"[subgraphs.billing]\n","mappings_toml":"","partial":["Account"]}}]}`}
	s.deps.FoundryRead = read
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	asOwner := as(ports.Actor{Source: ports.SourceUser, UserID: owner, WorkspaceID: m.ws})
	user := func(id string) access.Principal { return access.Principal{Kind: access.PrincipalUser, ID: id} }
	save := func(p access.Principal, subgraphs ...string) (*foundryv1.SetFoundryAccessGrantsResponse, error) {
		list := &foundryv1.FoundrySubgraphGrantList{}
		for _, name := range subgraphs {
			list.Refs = append(list.Refs, &foundryv1.FoundrySubgraphRef{OntologyId: m.ontology, Subgraph: name})
		}
		return client.SetFoundryAccessGrants(asOwner, &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: m.ws, Principal: principalToProto(p),
			SubgraphGrants: list})
	}
	restricted := func(userID string) bool {
		t.Helper()
		r, err := m.db.IsFoundryMemberRestricted(ctx, m.ws, userID)
		require.NoError(t, err)
		return r
	}
	held := func(p access.Principal) []string {
		t.Helper()
		rows, err := m.db.ListFoundryAccessSubgraphGrants(ctx, m.ws, []access.Principal{p})
		require.NoError(t, err)
		var out []string
		for _, r := range rows {
			out = append(out, r.Ref.Subgraph)
		}
		return out
	}
	targets := func(userID string) []access.Target {
		t.Helper()
		teams, err := m.db.FoundryTeamsOf(ctx, m.ws, userID)
		require.NoError(t, err)
		g := access.Grantee{WorkspaceID: m.ws, Principal: user(userID), Teams: teams}
		got, _, err := s.sourceReads(ctx).Targets(ctx, m.ws, g.Principals())
		require.NoError(t, err)
		slices.SortFunc(got, access.CompareTargets)
		return got
	}
	asMember := func(userID string) context.Context {
		return as(ports.Actor{Source: ports.SourceUser, UserID: userID, WorkspaceID: m.ws})
	}

	t.Run("the grant and its restriction commit together", func(t *testing.T) {
		s.deps.DB = failingSubgraphTx{m.db}
		_, err := save(user(bea), "billing")
		s.deps.DB = m.db
		assert.Equal(t, codes.Internal, status.Code(err), "%v", err)
		assert.False(t, restricted(bea), "the failed save restricts no one")
		assert.Empty(t, held(user(bea)), "nor keeps its grant")

		got, err := save(user(bea), "billing")
		require.NoError(t, err)
		require.Len(t, got.GetSubgraphGrants(), 1)
		assert.Equal(t, foundryv1.FoundrySubgraphGrantState_FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE, got.GetSubgraphGrants()[0].GetState())
		assert.True(t, restricted(bea), "a subgraph grant alone restricts the member")
	})

	t.Run("the member reads billing's part alone", func(t *testing.T) {
		_, err := save(user(ada), "billing")
		require.NoError(t, err)
		require.True(t, restricted(ada))
		assert.Equal(t, []access.Target{m.table("invoices")}, targets(ada), "payments needs core too")

		mine, err := client.GetMyFoundryAccess(asMember(ada), &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: m.ws})
		require.NoError(t, err)
		assert.True(t, mine.GetGrantee())
		assert.True(t, mine.GetHasGrants())
		assert.Equal(t, []string{m.ontology}, mine.GetOntologyIds())
		assert.Equal(t, []string{m.ontology}, mine.GetPartialOntologyIds())
		require.Len(t, mine.GetSubgraphGrants(), 1)
		assert.Equal(t, "billing", mine.GetSubgraphGrants()[0].GetSubgraph())
		assert.Equal(t, ada, mine.GetSubgraphGrants()[0].GetPrincipal().GetId())

		// Its reads: the agent is sent billing's table and billing's name alone.
		read.requests = nil
		_, err = client.ReadFoundryGraph(asMember(ada), &foundryv1.ReadFoundryGraphRequest{WorkspaceId: m.ws, OntologyId: m.ontology, LoadId: m.loadID,
			ReadsJson: `[{"entity":{"type":"Invoice","id":"i-1"}}]`})
		require.NoError(t, err)
		require.NotEmpty(t, read.requests)
		for _, r := range read.requests {
			var v struct {
				Sources   []string `json:"sources"`
				Subgraphs []string `json:"subgraphs"`
			}
			require.NoError(t, json.Unmarshal([]byte(r.GetVisibilityJson()), &v), r.GetVisibilityJson())
			assert.Equal(t, []string{ontologyagent.TableSourceID(m.conn, "invoices")}, v.Sources)
			assert.Equal(t, []string{"billing"}, v.Subgraphs)
		}

		// What it's told of the ontology's subgraphs: billing, not core, which billing uses.
		one, err := client.GetFoundryOntology(asMember(ada), &foundryv1.GetFoundryOntologyRequest{WorkspaceId: m.ws, OntologyId: m.ontology})
		require.NoError(t, err)
		assert.True(t, one.GetOntology().GetPartialAccess())
		var names []string
		for _, sg := range one.GetOntology().GetSubgraphs() {
			names = append(names, sg.GetName())
		}
		assert.Equal(t, []string{"billing"}, names)

		// Founder: the member's thread holds billing's table alone.
		sent, err := client.SendFoundryAgentMessage(asMember(ada), &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: m.ws, ClientToken: id.New(),
			Input: textInput("What's overdue?")})
		require.NoError(t, err)
		thread, err := m.db.GetFoundryAgentThread(ctx, m.ws, sent.GetTurn().GetThreadId())
		require.NoError(t, err)
		require.NotNil(t, thread.Granted, "a grantee's thread keeps what its grants held")
		assert.Equal(t, []access.Target{m.table("invoices")}, thread.Granted.Targets)

		// The Analyst: a pick of core reads as one that doesn't exist.
		_, err = client.AskFoundryQuestion(asMember(ada), &foundryv1.AskFoundryQuestionRequest{WorkspaceId: m.ws, OntologyId: m.ontology,
			Question: "Who pays?", ClientToken: id.New(), Scope: &foundryv1.FoundryQuestionScope{
				Mode: &foundryv1.FoundryQuestionScope_Pick_{Pick: &foundryv1.FoundryQuestionScope_Pick{Subgraphs: []string{"core"}}}}})
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		assert.Equal(t, "scope.pick names `core`, which is not a subgraph of this ontology you can read", status.Convert(err).Message())
		asked, err := client.AskFoundryQuestion(asMember(ada), &foundryv1.AskFoundryQuestionRequest{WorkspaceId: m.ws, OntologyId: m.ontology,
			Question: "Who pays?", ClientToken: id.New(), Scope: &foundryv1.FoundryQuestionScope{
				Mode: &foundryv1.FoundryQuestionScope_Pick_{Pick: &foundryv1.FoundryQuestionScope_Pick{Subgraphs: []string{"billing"}}}}})
		require.NoError(t, err, "its own subgraph it may pick")
		q, err := m.db.GetFoundryQuestion(ctx, m.ontology, asked.GetQuestion().GetId())
		require.NoError(t, err)
		require.NotNil(t, q.Grantee)
		assert.Equal(t, user(ada), *q.Grantee, "asked as the member, for the worker to read its grants")
	})

	t.Run("a team's grant restricts its members and reaches them", func(t *testing.T) {
		team := &foundrymodel.FoundryTeam{ID: id.New(), WorkspaceID: m.ws, Name: "Accounts", MemberUserIDs: []string{cy}}
		require.NoError(t, m.db.CreateFoundryTeam(ctx, team))
		teamP := access.Principal{Kind: access.PrincipalTeam, ID: team.ID}
		_, err := save(teamP, "core")
		require.NoError(t, err)
		assert.True(t, restricted(cy), "the team's grant restricts its member")
		assert.Equal(t, []access.Target{m.table("customers")}, targets(cy))
		mine, err := client.GetMyFoundryAccess(asMember(cy), &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: m.ws})
		require.NoError(t, err)
		assert.True(t, mine.GetGrantee())
		require.Len(t, mine.GetSubgraphGrants(), 1)
		assert.Equal(t, team.ID, mine.GetSubgraphGrants()[0].GetPrincipal().GetId(), "listed as the team's")

		// Ada joins: billing and core together give payments too, the whole load.
		members := func(userIDs ...string) error {
			_, err := client.UpdateFoundryTeam(asOwner, &foundryv1.UpdateFoundryTeamRequest{WorkspaceId: m.ws, TeamId: team.ID, Name: team.Name,
				MemberUserIds: userIDs})
			return err
		}
		require.NoError(t, members(cy, ada))
		assert.Equal(t, []access.Target{m.table("customers"), m.table("invoices"), m.table("payments")}, targets(ada))
		mine, err = client.GetMyFoundryAccess(asMember(ada), &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: m.ws})
		require.NoError(t, err)
		assert.Equal(t, []string{m.ontology}, mine.GetOntologyIds())
		assert.Empty(t, mine.GetPartialOntologyIds(), "it holds the load whole")
		require.NoError(t, members(cy))
		assert.True(t, restricted(ada))
		assert.Equal(t, []access.Target{m.table("invoices")}, targets(ada), "off the team, billing's part again")

		// A member with raw access can't join a team its subgraph grant
		// confines, nor be on one given a subgraph.
		err = members(cy, raw)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
		assert.Contains(t, status.Convert(err).Message(), "outside Foundry")
		assert.False(t, restricted(raw))
		rawTeam := &foundrymodel.FoundryTeam{ID: id.New(), WorkspaceID: m.ws, Name: "Raw", MemberUserIDs: []string{raw}}
		require.NoError(t, m.db.CreateFoundryTeam(ctx, rawTeam))
		rawP := access.Principal{Kind: access.PrincipalTeam, ID: rawTeam.ID}
		_, err = save(rawP, "billing")
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
		assert.Contains(t, status.Convert(err).Message(), "outside Foundry")
		assert.Empty(t, held(rawP), "nothing is saved")
		assert.False(t, restricted(raw))
	})

	t.Run("revoking leaves the restriction", func(t *testing.T) {
		got, err := save(user(ada))
		require.NoError(t, err)
		assert.Empty(t, got.GetSubgraphGrants())
		assert.Empty(t, held(user(ada)))
		assert.True(t, restricted(ada), "taking the grant away widens nothing")
		assert.Empty(t, targets(ada))
		mine, err := client.GetMyFoundryAccess(asMember(ada), &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: m.ws})
		require.NoError(t, err)
		assert.True(t, mine.GetGrantee())
		assert.Empty(t, mine.GetOntologyIds(), "it reads nothing, not everything")
		_, err = client.GetFoundryOntology(asMember(ada), &foundryv1.GetFoundryOntologyRequest{WorkspaceId: m.ws, OntologyId: m.ontology})
		assert.Equal(t, codes.NotFound, status.Code(err), "%v", err)

		// Bea still holds billing, so her restriction can't be lifted; once
		// it's taken away, it can.
		_, err = client.SetFoundryMemberRestricted(asOwner, &foundryv1.SetFoundryMemberRestrictedRequest{WorkspaceId: m.ws, UserId: bea})
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
		assert.True(t, restricted(bea))
		_, err = save(user(bea))
		require.NoError(t, err)
		_, err = client.SetFoundryMemberRestricted(asOwner, &foundryv1.SetFoundryMemberRestrictedRequest{WorkspaceId: m.ws, UserId: bea})
		require.NoError(t, err)
		assert.False(t, restricted(bea))
	})

	t.Run("a member with raw access is given nothing", func(t *testing.T) {
		_, err := save(user(raw), "billing")
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
		assert.Contains(t, status.Convert(err).Message(), "outside Foundry")
		assert.Empty(t, held(user(raw)))
		assert.False(t, restricted(raw))
	})
}
