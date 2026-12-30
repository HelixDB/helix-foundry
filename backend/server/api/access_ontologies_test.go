package api

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/helixdb/helix-foundry/backend/dashboard"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

var userNine = access.Principal{Kind: access.PrincipalUser, ID: "user-9"}

// limitService is accessService with everything in the workspace given to
// the agent's key and to user-9, a restricted member, so both read Billing
// (ont-1) and Payroll (ont-3) until a limit says otherwise.
func limitService(t *testing.T) (*Service, *accessStore) {
	t.Helper()
	s, store := accessService(t)
	store.restricted["ws-1"] = []string{"user-9"}
	store.grants = append(store.grants,
		foundrymodel.FoundryAccessGrant{ID: "g-ws", WorkspaceID: "ws-1", Principal: agentKey, Target: access.WorkspaceTarget()},
		foundrymodel.FoundryAccessGrant{ID: "g-ws-9", WorkspaceID: "ws-1", Principal: userNine, Target: access.WorkspaceTarget()})
	return s, store
}

// limit limits p to ids in the fake store.
func (s *accessStore) limit(t *testing.T, p access.Principal, ids ...string) {
	t.Helper()
	require.NoError(t, s.LimitFoundryAccessOntologies(t.Context(), "ws-1", p, ids, nil))
}

func onlyOntologies(ids ...string) *foundryv1.FoundryOntologyLimit {
	return &foundryv1.FoundryOntologyLimit{Limit: &foundryv1.FoundryOntologyLimit_Only_{Only: &foundryv1.FoundryOntologyLimit_Only{OntologyIds: ids}}}
}

var noLimit = &foundryv1.FoundryOntologyLimit{Limit: &foundryv1.FoundryOntologyLimit_None{None: &emptypb.Empty{}}}

// Every method of an ontology refuses an ontology outside the caller's limit
// exactly as one that doesn't exist, and admits those within it, and every
// one while there is no limit.
func TestOntologyLimitOnEveryMethod(t *testing.T) {
	s, store := limitService(t)
	admit := func(m protoreflect.MethodDescriptor, p access.Principal, ontologyID string) error {
		req := newMessage(t, m.Input())
		req.ProtoReflect().Set(m.Input().Fields().ByName("workspace_id"), protoreflect.ValueOfString("ws-1"))
		req.ProtoReflect().Set(m.Input().Fields().ByName("ontology_id"), protoreflect.ValueOfString(ontologyID))
		_, err := s.admit(t.Context(), access.Grantee{WorkspaceID: "ws-1", Principal: p}, access.RuleOf(fullMethod(m)), req)
		return err
	}
	each := func(check func(m protoreflect.MethodDescriptor, p access.Principal)) {
		n := 0
		for _, m := range servedMethods(t) {
			if rule := access.RuleOf(fullMethod(m)); rule == access.Ontology || rule == access.Workflows {
				n++
				check(m, agentKey)
				check(m, userNine)
			}
		}
		if n < 20 {
			t.Fatalf("only %d methods are an ontology's", n)
		}
	}
	each(func(m protoreflect.MethodDescriptor, p access.Principal) {
		if err := admit(m, p, "ont-1"); err != nil {
			t.Errorf("no limit: %s as %s: %v", m.Name(), p.ID, err)
		}
	})
	store.limit(t, agentKey, "ont-3")
	store.limit(t, userNine, "ont-3")
	each(func(m protoreflect.MethodDescriptor, p access.Principal) {
		missing := admit(m, p, "ont-404")
		if err := admit(m, p, "ont-1"); status.Code(err) != codes.NotFound || err.Error() != missing.Error() {
			t.Errorf("outside: %s as %s: %v, want %v", m.Name(), p.ID, err, missing)
		}
		if err := admit(m, p, "ont-3"); err != nil {
			t.Errorf("within: %s as %s: %v", m.Name(), p.ID, err)
		}
	})
}

// A limit only takes away: an ontology it names that the grants don't give
// stays out of reach, one naming only deleted ontologies or none at all
// leaves nothing, and lifting it gives back what the grants give.
func TestOntologyLimitDiscovery(t *testing.T) {
	s, store := limitService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	reads := func(who ports.Actor) []string {
		t.Helper()
		listed, err := client.ListFoundryOntologies(as(who), &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		mine, err := client.GetMyFoundryAccess(as(who), &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		ids := []string{}
		for _, o := range listed.GetOntologies() {
			ids = append(ids, o.GetId())
		}
		slices.Sort(ids)
		assert.Equal(t, ids, append([]string{}, mine.GetOntologyIds()...), "GetMyFoundryAccess says the same")
		return ids
	}
	both := []string{"ont-1", "ont-3"}
	for _, who := range []ports.Actor{agent, member} {
		assert.Equal(t, both, reads(who), "no limit")
	}

	store.limit(t, agentKey, "ont-3")
	assert.Equal(t, []string{"ont-3"}, reads(agent))
	assert.Equal(t, both, reads(member), "another principal's limit isn't theirs")

	// The limit names Payroll, which General and Stripe don't give.
	store.grants = slices.DeleteFunc(store.grants, func(g foundrymodel.FoundryAccessGrant) bool { return g.ID == "g-ws" })
	assert.Empty(t, reads(agent), "a limit adds nothing")
	store.grants = append(store.grants, foundrymodel.FoundryAccessGrant{ID: "g-ws", WorkspaceID: "ws-1", Principal: agentKey, Target: access.WorkspaceTarget()})

	now := time.Now()
	store.ontologies["ont-3"].DeletedAt = &now
	inputs := store.inputs["ont-3"]
	delete(store.inputs, "ont-3")
	assert.Empty(t, reads(agent), "every ontology of the limit deleted: nothing, never everything")
	store.ontologies["ont-3"].DeletedAt, store.inputs["ont-3"] = nil, inputs

	store.limit(t, agentKey)
	assert.Empty(t, reads(agent), "a limit to no ontology")
	require.NoError(t, store.UnlimitFoundryAccessOntologies(t.Context(), "ws-1", agentKey))
	assert.Equal(t, both, reads(agent), "lifted")

	// A member's limit holds what their teams give too, and holds no more
	// once they are an owner or admin.
	store.grants = slices.DeleteFunc(store.grants, func(g foundrymodel.FoundryAccessGrant) bool { return g.Principal == userNine })
	store.teams = append(store.teams, foundrymodel.FoundryTeam{ID: "team-1", WorkspaceID: "ws-1", Name: "Finance", MemberUserIDs: []string{"user-9"}})
	store.grants = append(store.grants, foundrymodel.FoundryAccessGrant{ID: "g-team", WorkspaceID: "ws-1",
		Principal: access.Principal{Kind: access.PrincipalTeam, ID: "team-1"}, Target: access.WorkspaceTarget()})
	assert.Equal(t, both, reads(member))
	store.limit(t, userNine, "ont-1")
	assert.Equal(t, []string{"ont-1"}, reads(member))
	s.deps.People = accessPeople{"user-9": {Role: ports.RoleAdmin}}
	listed, err := client.ListFoundryOntologies(as(ports.Actor{Source: ports.SourceUser, UserID: "user-9", WorkspaceID: "ws-1"}), &foundryv1.ListFoundryOntologiesRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.Greater(t, len(listed.GetOntologies()), 1, "an admin reads by their role")
}

// GetMyFoundryAccess names no ontology outside the limit through the
// subgraphs granted of it either.
func TestOntologyLimitHidesSubgraphGrants(t *testing.T) {
	s, store := limitService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	for _, id := range []string{"ont-1", "ont-3"} {
		store.subgraphGrants = append(store.subgraphGrants, foundrymodel.FoundryAccessSubgraphGrant{ID: "sg-" + id, WorkspaceID: "ws-1", Principal: agentKey,
			Ref: foundrymodel.SubgraphRef{OntologyID: id, Subgraph: "billing"}})
	}
	store.limit(t, agentKey, "ont-3")
	mine, err := client.GetMyFoundryAccess(as(agent), &foundryv1.GetMyFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	require.Len(t, mine.GetSubgraphGrants(), 1)
	assert.Equal(t, "ont-3", mine.GetSubgraphGrants()[0].GetOntologyId())
}

// A document only an ontology outside the limit holds is not named or read,
// whatever set it is in.
func TestOntologyLimitDocuments(t *testing.T) {
	s, store := limitService(t)
	store.documents = append(store.documents,
		&foundrymodel.FoundryDocument{ID: "doc-1", WorkspaceID: "ws-1", SetID: "set-general", Name: "contract.md", MediaType: foundrymodel.FoundryMediaMarkdown},
		&foundrymodel.FoundryDocument{ID: "doc-3", WorkspaceID: "ws-1", SetID: "set-general", Name: "pay.md", MediaType: foundrymodel.FoundryMediaMarkdown},
		&foundrymodel.FoundryDocument{ID: "doc-loose", WorkspaceID: "ws-1", SetID: "set-general", Name: "notes.md", MediaType: foundrymodel.FoundryMediaMarkdown})
	store.holding["doc-1"], store.holding["doc-3"] = []string{"ont-1"}, []string{"ont-1", "ont-3"}
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	named := func() []string {
		t.Helper()
		got, err := client.ListFoundryDocuments(as(agent), &foundryv1.ListFoundryDocumentsRequest{WorkspaceId: "ws-1", Ids: []string{"doc-1", "doc-3", "doc-loose"}})
		require.NoError(t, err)
		var ids []string
		for _, d := range got.GetDocuments() {
			ids = append(ids, d.GetId())
		}
		return ids
	}
	assert.Equal(t, []string{"doc-1", "doc-3", "doc-loose"}, named(), "no limit: as before")
	store.limit(t, agentKey, "ont-3")
	assert.Equal(t, []string{"doc-3"}, named())
	content := func(id string) error {
		_, err := client.GetFoundryDocumentContent(as(agent), &foundryv1.GetFoundryDocumentContentRequest{WorkspaceId: "ws-1", Id: id})
		return err
	}
	assert.Equal(t, content("doc-404").Error(), content("doc-1").Error())
	assert.NotEqual(t, codes.NotFound, status.Code(content("doc-3")), "within the limit it reaches the document's bytes")
}

// Setting a limit: who may have one, what it may name, and what it must say.
// A save that doesn't name it leaves it alone.
func TestSetOntologyLimit(t *testing.T) {
	s, store := limitService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	store.teams = append(store.teams, foundrymodel.FoundryTeam{ID: "team-1", WorkspaceID: "ws-1", Name: "Finance"})
	s.deps.People = accessPeople{"user-1": {Role: ports.RoleOwner}, "user-5": {Role: ports.RoleMember}, "user-9": {Role: ports.RoleMember}}
	everything := []*foundryv1.FoundryAccessTarget{{Kind: foundryv1.FoundryAccessTarget_KIND_WORKSPACE}}
	set := func(p access.Principal, targets []*foundryv1.FoundryAccessTarget, limit *foundryv1.FoundryOntologyLimit) (*foundryv1.SetFoundryAccessGrantsResponse, error) {
		return client.SetFoundryAccessGrants(as(person), &foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: "ws-1", Principal: principalToProto(p),
			Targets: targets, OntologyLimit: limit})
	}
	tooMany := make([]string, maxOntologiesPerLimit+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprint("ont-", i)
	}
	unrestricted := access.Principal{Kind: access.PrincipalUser, ID: "user-5"}
	for name, tc := range map[string]struct {
		principal access.Principal
		targets   []*foundryv1.FoundryAccessTarget
		limit     *foundryv1.FoundryOntologyLimit
		code      codes.Code
	}{
		"a limit that says nothing":             {agentKey, everything, &foundryv1.FoundryOntologyLimit{}, codes.InvalidArgument},
		"a team's":                              {access.Principal{Kind: access.PrincipalTeam, ID: "team-1"}, nil, onlyOntologies("ont-1"), codes.InvalidArgument},
		"too many":                              {agentKey, everything, onlyOntologies(tooMany...), codes.InvalidArgument},
		"an ontology the workspace lacks":       {agentKey, everything, onlyOntologies("ont-1", "ont-404"), codes.NotFound},
		"another workspace's":                   {agentKey, everything, onlyOntologies("ont-2"), codes.NotFound},
		"an ontology with no id":                {agentKey, everything, onlyOntologies(""), codes.NotFound},
		"an unrestricted member, given nothing": {unrestricted, nil, onlyOntologies("ont-1"), codes.FailedPrecondition},
	} {
		if _, err := set(tc.principal, tc.targets, tc.limit); status.Code(err) != tc.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	assert.Empty(t, store.ontologyLimits, "a refusal limits no one")

	got, err := set(agentKey, everything, onlyOntologies("ont-3"))
	require.NoError(t, err)
	assert.Equal(t, []string{"ont-3"}, got.GetOntologyLimit().GetOntologyIds())
	assert.Equal(t, "cred-1", got.GetOntologyLimit().GetPrincipal().GetId())
	got, err = set(agentKey, everything, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"ont-3"}, got.GetOntologyLimit().GetOntologyIds(), "a save that doesn't name it leaves it")
	got, err = set(agentKey, everything, onlyOntologies())
	require.NoError(t, err)
	assert.NotNil(t, got.GetOntologyLimit(), "a limit to none is a limit")
	assert.Empty(t, got.GetOntologyLimit().GetOntologyIds())
	got, err = set(unrestricted, everything, onlyOntologies("ont-1"))
	require.NoError(t, err, "given sources in the same save, they are restricted by it")
	assert.Equal(t, []string{"ont-1"}, got.GetOntologyLimit().GetOntologyIds())
	_, err = set(userNine, nil, onlyOntologies("ont-1"))
	require.NoError(t, err, "a restricted member holding nothing yet")

	listed, err := client.ListFoundryAccess(as(person), &foundryv1.ListFoundryAccessRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.Len(t, listed.GetOntologyLimits(), 3)
	for _, o := range listed.GetOntologies() {
		for _, r := range append(o.GetReaders(), o.GetPartialReaders()...) {
			if r.GetId() == "cred-1" || r.GetId() == "user-5" && o.GetOntologyId() != "ont-1" {
				t.Errorf("%s says it is read by %s, whose limit leaves it out", o.GetOntologyId(), r.GetId())
			}
		}
	}

	got, err = set(agentKey, everything, noLimit)
	require.NoError(t, err)
	assert.Nil(t, got.GetOntologyLimit())
	got, err = set(access.Principal{Kind: access.PrincipalTeam, ID: "team-1"}, nil, noLimit)
	require.NoError(t, err, "lifting is always allowed")
	assert.Nil(t, got.GetOntologyLimit())

	// The shared Slack bot that reads the whole workspace is held by no grant, so by no limit.
	store.slackBot, store.slackBotScope = "cred-1", foundrymodel.SlackBotWorkspace{}
	if _, err := set(agentKey, everything, onlyOntologies("ont-3")); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("a bot that reads the workspace: %v", err)
	}
	store.slackBotScope = foundrymodel.SlackBotSources{}
	if _, err := set(agentKey, everything, onlyOntologies("ont-3")); err != nil {
		t.Errorf("a bot that reads its sources: %v", err)
	}
}

// A change warns of no loss to someone whose limit leaves the ontology out.
func TestPreviewLeavesOutTheLimited(t *testing.T) {
	s, store := limitService(t)
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	store.limit(t, agentKey, "ont-1")
	got, err := client.PreviewFoundryAccessChange(as(person), &foundryv1.PreviewFoundryAccessChangeRequest{WorkspaceId: "ws-1",
		Change: &foundryv1.FoundryAccessChange{Change: &foundryv1.FoundryAccessChange_DeleteConnector{DeleteConnector: "conn-pg"}}})
	require.NoError(t, err)
	var losers []string
	for _, l := range got.GetLosses() {
		if l.GetOntologyId() == "ont-3" {
			losers = append(losers, l.GetPrincipal().GetId())
		}
	}
	assert.Equal(t, []string{"user-9"}, losers)
}

// Founder and dashboards name no ontology outside a member's limit, and a
// conversation begun before the limit took an ontology away is theirs no more.
func TestOntologyLimitFounderAndDashboards(t *testing.T) {
	s, held := limitService(t)
	s.deps.Cfg.Foundry.Agent.Enabled = true
	s.deps.People = accessPeople{"user-9": {Role: ports.RoleMember}}
	pinned := time.Now()
	tile := func(id, ontology string) string {
		return `{"id":"` + id + `","title":"` + id + `","ontology_id":"` + ontology + `","load":{"kind":"current"},"query":{"start":{"type":"Customer"},"return":{"count":{}}},"visual":{"kind":"figure"}}`
	}
	dash := func(id, tiles, rows string) *foundrymodel.FoundryDashboard {
		return &foundrymodel.FoundryDashboard{ID: id, WorkspaceID: "ws-1", Name: id, PinnedAt: &pinned, Spec: []byte(`{"v":1,"tiles":[` + tiles + `],"layout":{"rows":` + rows + `}}`)}
	}
	store := &founderStore{accessStore: held, agent: newAgentStore(), dashboards: map[string]*foundrymodel.FoundryDashboard{
		"dash-both":  dash("dash-both", tile("a", "ont-1")+","+tile("b", "ont-3")+","+tile("c", "ont-3"), `[["a","b"],["c"]]`),
		"dash-out":   dash("dash-out", tile("a", "ont-3"), `[["a"]]`),
		"dash-empty": dash("dash-empty", "", "[]"),
		"dash-bad":   {ID: "dash-bad", WorkspaceID: "ws-1", Name: "dash-bad", PinnedAt: &pinned, Spec: []byte(`{`)},
	}}
	s.deps.DB = store
	conn, as := served(t, s)
	client := foundryv1.NewFoundryServiceClient(conn)
	nine := as(ports.Actor{Source: ports.SourceUser, UserID: "user-9", WorkspaceID: "ws-1"})
	send := func(token, thread string, page *foundryv1.FoundryAgentPageContext) (*foundryv1.FoundryAgentTurnResponse, error) {
		return client.SendFoundryAgentMessage(nine, &foundryv1.SendFoundryAgentMessageRequest{WorkspaceId: "ws-1", ClientToken: token, ThreadId: thread,
			Input: textInput("Who pays?"), PageContext: page})
	}
	dashboards := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		listed, err := client.ListFoundryDashboards(nine, &foundryv1.ListFoundryDashboardsRequest{WorkspaceId: "ws-1"})
		require.NoError(t, err)
		for _, d := range listed.GetDashboards() {
			assert.Empty(t, d.GetSpecJson(), "a list has no specs")
			got, err := client.GetFoundryDashboard(nine, &foundryv1.GetFoundryDashboardRequest{WorkspaceId: "ws-1", Id: d.GetId()})
			require.NoError(t, err)
			out[d.GetId()] = got.GetDashboard().GetSpecJson()
		}
		return out
	}
	before, err := send("nine-1", "", &foundryv1.FoundryAgentPageContext{OntologyId: "ont-3"})
	require.NoError(t, err)
	assert.Equal(t, "ont-3", before.GetTurn().GetPageContext().GetOntologyId())
	all := dashboards()
	assert.Len(t, all, 4, "no limit: as before")
	assert.Equal(t, string(store.dashboards["dash-both"].Spec), all["dash-both"])

	time.Sleep(time.Millisecond)
	held.limit(t, userNine, "ont-1")
	kept := dashboards()
	assert.Len(t, kept, 2)
	assert.Contains(t, kept, "dash-empty")
	both, err := dashboard.ParseSpec([]byte(kept["dash-both"]))
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"a"}}, both.Rows(), "without the other ontology's tiles")
	assert.Equal(t, []string{"ont-1"}, both.Ontologies())
	for _, id := range []string{"dash-out", "dash-bad"} {
		_, err := client.GetFoundryDashboard(nine, &foundryv1.GetFoundryDashboardRequest{WorkspaceId: "ws-1", Id: id})
		assert.Equal(t, codes.NotFound, status.Code(err), id)
	}

	_, err = client.GetFoundryAgentThread(nine, &foundryv1.GetFoundryAgentThreadRequest{WorkspaceId: "ws-1", Id: before.GetThread().GetId()})
	assert.Equal(t, codes.NotFound, status.Code(err), "begun before the limit")
	_, err = send("nine-2", before.GetThread().GetId(), nil)
	assert.Equal(t, codes.NotFound, status.Code(err), "nor sent to")
	for name, page := range map[string]*foundryv1.FoundryAgentPageContext{"ontology": {OntologyId: "ont-3"}, "dashboard": {DashboardId: "dash-out"}} {
		got, err := send("nine-"+name, "", page)
		require.NoError(t, err)
		assert.Nil(t, got.GetTurn().GetPageContext(), "%s outside the limit", name)
	}
	listed, err := client.ListFoundryAgentThreads(nine, &foundryv1.ListFoundryAgentThreadsRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.Len(t, listed.GetThreads(), 2, "those begun since")
	held.limit(t, userNine, "ont-1", "ont-3")
	listed, err = client.ListFoundryAgentThreads(nine, &foundryv1.ListFoundryAgentThreadsRequest{WorkspaceId: "ws-1"})
	require.NoError(t, err)
	assert.Len(t, listed.GetThreads(), 2, "a wider limit takes none away")
	require.NoError(t, held.UnlimitFoundryAccessOntologies(t.Context(), "ws-1", userNine))
	_, err = client.GetFoundryAgentThread(nine, &foundryv1.GetFoundryAgentThreadRequest{WorkspaceId: "ws-1", Id: before.GetThread().GetId()})
	assert.NoError(t, err, "lifted, it is theirs again")
}

// A call of the workspace (a send) records under no run of an ontology the
// limit leaves out, as if there were no such run.
func TestOntologyLimitTrackedRun(t *testing.T) {
	s, acc := accessService(t)
	s.deps.DB = newWorkflowStore(acc)
	conn, as := served(t, s)
	started, err := foundryv1.NewFoundryServiceClient(conn).StartFoundryWorkflowRun(as(agent), &foundryv1.StartFoundryWorkflowRunRequest{
		WorkspaceId: "ws-1", OntologyId: "ont-1", WorkflowId: startRun(t, s, "the owner's").GetWorkflowId(), Input: "the agent's"})
	require.NoError(t, err)
	run := started.GetRun().GetId()
	key := access.WithCaller(t.Context(), access.Grantee{WorkspaceID: "ws-1", Principal: agentKey})
	_, err = s.trackedRun(key, "ws-1", "", run)
	require.NoError(t, err)
	acc.limit(t, agentKey, "ont-3")
	_, missing := s.trackedRun(key, "ws-1", "", "run-none")
	_, err = s.trackedRun(key, "ws-1", "", run)
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Equal(t, missing.Error(), err.Error())
}

// A save's audit event says whether it limits or lifts, and what it does to
// Sync status, never which ontologies.
func TestOntologyLimitAudit(t *testing.T) {
	e := entries()[foundryv1.FoundryService_SetFoundryAccessGrants_FullMethodName]
	on := true
	for want, limit := range map[string]*foundryv1.FoundryOntologyLimit{
		"only": onlyOntologies("ont-3"), "none": noLimit, "": nil,
	} {
		ev := e.event(audit.User{ID: "user-1", Source: audit.UserApp}, (&foundryv1.SetFoundryAccessGrantsRequest{WorkspaceId: "ws-1",
			Principal: principalToProto(agentKey), OntologyLimit: limit, SyncStatus: &on}).ProtoReflect())
		assert.Equal(t, want, ev.Details.Fields["ontology_limit.limit"])
		assert.Equal(t, "true", ev.Details.Fields["sync_status"])
		assert.Equal(t, limit != nil, slices.Contains(ev.Details.Changed, "ontology_limit"))
		assert.NotContains(t, fmt.Sprint(ev), "ont-3")
	}
}
