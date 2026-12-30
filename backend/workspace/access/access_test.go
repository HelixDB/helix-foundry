package access_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// methods are the full names of every method Foundry serves.
func methods() []string {
	var out []string
	for _, desc := range []grpc.ServiceDesc{foundryv1.FoundryService_ServiceDesc, foundryv1.FoundryEventsService_ServiceDesc} {
		for _, m := range desc.Methods {
			out = append(out, "/"+desc.ServiceName+"/"+m.MethodName)
		}
		for _, s := range desc.Streams {
			out = append(out, "/"+desc.ServiceName+"/"+s.StreamName)
		}
	}
	return out
}

// Every method Foundry serves has a rule written for it, and the table names
// nothing else: a method added later is refused to grantees until someone
// decides, and says so here.
func TestRulesNameEveryMethod(t *testing.T) {
	served := methods()
	named := access.RuleMethods()
	for _, m := range served {
		if !slices.Contains(named, m) {
			t.Errorf("%s has no rule", m)
		}
	}
	for _, m := range named {
		if !slices.Contains(served, m) {
			t.Errorf("the rule for %s names no method Foundry serves", m)
		}
	}
}

// A method the table doesn't name, a misspelling or another service's,
// refuses every grantee.
func TestUnknownMethodsDeny(t *testing.T) {
	for _, m := range []string{"", "/helix.foundry.v1.FoundryService/Nope", "/helix.backend.v1.BackendService/GetWorkspace"} {
		if access.RuleOf(m) != access.Deny || access.GranteeAdmits(m) {
			t.Fatalf("%q admits a grantee", m)
		}
	}
}

// A grantee only ever reads, apart from asking and cancelling its own
// questions, talking to Founder in its own threads and keeping them, linking its own Slack
// account and signing it in for Founder's search, starting and finishing its
// own workflow runs, a partner app's install sending to its API sources, and a
// key with the Syncs permission syncing a connector: no other method whose name
// says it writes admits one, the runs need the Workflows permission, sending
// needs Sources, syncing needs Syncs, and Founder's cards stay refused.
func TestGranteesNeverWrite(t *testing.T) {
	writes := []string{"Create", "Update", "Delete", "Set", "Settle", "Put", "Move", "Revise", "Generate", "Sync", "Test", "Complete",
		"Revoke", "Stop", "Resume", "Detect", "Send", "Validate", "Start", "Finish", "Assess", "Execute", "Refresh", "Dismiss"}
	runs := []string{foundryv1.FoundryService_StartFoundryWorkflowRun_FullMethodName, foundryv1.FoundryService_FinishFoundryWorkflowRun_FullMethodName}
	threads := []string{foundryv1.FoundryService_SendFoundryAgentMessage_FullMethodName, foundryv1.FoundryService_DeleteFoundryAgentThread_FullMethodName,
		// How it keeps its own threads: pins, groups, marks, its setting.
		foundryv1.FoundryService_UpdateFoundryAgentThread_FullMethodName, foundryv1.FoundryService_CreateFoundryAgentThreadGroup_FullMethodName,
		foundryv1.FoundryService_UpdateFoundryAgentThreadGroup_FullMethodName, foundryv1.FoundryService_DeleteFoundryAgentThreadGroup_FullMethodName,
		foundryv1.FoundryService_SetFoundryAgentThreadSettings_FullMethodName,
		// Its own Slack account, and its sign-in for Founder's search.
		foundryv1.FoundryService_CreateFoundrySlackLink_FullMethodName, foundryv1.FoundryService_DeleteFoundrySlackLink_FullMethodName,
		foundryv1.FoundryService_StartFoundrySlackUserSearch_FullMethodName, foundryv1.FoundryService_FinishFoundrySlackUserSearch_FullMethodName,
		foundryv1.FoundryService_DeleteFoundrySlackUserSearch_FullMethodName,
		// Its own Gmail sign-in.
		foundryv1.FoundryService_StartFoundryGmail_FullMethodName, foundryv1.FoundryService_FinishFoundryGmail_FullMethodName,
		foundryv1.FoundryService_DeleteFoundryGmail_FullMethodName}
	sends := []string{foundryv1.FoundryEventsService_SendFoundryEvents_FullMethodName}
	syncs := []string{foundryv1.FoundryService_SyncConnector_FullMethodName, foundryv1.FoundryService_GetConnectorSync_FullMethodName,
		foundryv1.FoundryService_CancelConnectorSync_FullMethodName}
	for _, m := range methods() {
		name := m[strings.LastIndex(m, "/")+1:]
		for _, w := range writes {
			if strings.HasPrefix(name, w) && access.GranteeAdmits(m) && !slices.Contains(runs, m) && !slices.Contains(threads, m) && !slices.Contains(sends, m) &&
				!slices.Contains(syncs, m) {
				t.Errorf("%s admits a grantee", m)
			}
		}
	}
	for _, m := range threads {
		if access.RuleOf(m) != access.Workspace {
			t.Errorf("%s: rule %v, want Workspace", m, access.RuleOf(m))
		}
	}
	for _, m := range runs {
		if access.RuleOf(m) != access.Workflows {
			t.Errorf("%s: rule %v, want Workflows", m, access.RuleOf(m))
		}
	}
	// Sources admits exactly listing connectors (narrowed to the API sources given) and sending
	// to them, and never a Reader, which changes nothing.
	for _, m := range methods() {
		want := slices.Contains(sends, m) || m == foundryv1.FoundryService_ListConnectors_FullMethodName
		if got := access.RuleOf(m) == access.Sources; got != want {
			t.Errorf("%s: Sources is %v, want %v", m, got, want)
		}
		if access.RuleOf(m) == access.Sources && access.ReaderAdmits(m) {
			t.Errorf("%s admits a Reader", m)
		}
	}
	// Syncs admits exactly starting a sync, reading one and cancelling one,
	// never listing a connector's syncs, and never a Reader.
	for _, m := range methods() {
		if got, want := access.RuleOf(m) == access.Syncs, slices.Contains(syncs, m); got != want {
			t.Errorf("%s: Syncs is %v, want %v", m, got, want)
		}
		if access.RuleOf(m) == access.Syncs && access.ReaderAdmits(m) {
			t.Errorf("%s admits a Reader", m)
		}
	}
	if access.GranteeAdmits(foundryv1.FoundryService_ListConnectorSyncs_FullMethodName) {
		t.Error("ListConnectorSyncs admits a grantee")
	}
}

func TestPrincipalKindRoundTrip(t *testing.T) {
	for _, k := range []access.PrincipalKind{access.PrincipalUser, access.PrincipalServiceCredential, access.PrincipalTeam} {
		got, err := access.ParsePrincipalKind(k.String())
		if err != nil || got != k {
			t.Fatalf("%v: %v, %v", k, got, err)
		}
	}
	for _, s := range []string{"", "User", "agent"} {
		if _, err := access.ParsePrincipalKind(s); err == nil {
			t.Fatalf("%q parsed", s)
		}
	}
	if access.PrincipalKind(0).String() != "" {
		t.Fatal("the zero kind has a name")
	}
}

// A call that never passed the access check is the host's.
func TestCallerFrom(t *testing.T) {
	if _, ok := access.CallerFrom(context.Background()).(access.Host); !ok {
		t.Fatal("no caller is not the host")
	}
	if _, ok := access.GranteeFrom(context.Background()); ok {
		t.Fatal("no caller is a grantee")
	}
	g := access.Grantee{WorkspaceID: "ws", Principal: access.Principal{Kind: access.PrincipalUser, ID: "u"}}
	got, ok := access.GranteeFrom(access.WithCaller(context.Background(), g))
	if !ok || got.Principal != g.Principal {
		t.Fatalf("got %+v, %v", got, ok)
	}
	if _, ok := access.GranteeFrom(access.WithCaller(context.Background(), access.Host{})); ok {
		t.Fatal("the host is a grantee")
	}
}

// A reader is no grantee, whose questions are its own as a grantee's are;
// the host's are everyone's.
func TestReaderFrom(t *testing.T) {
	bot := access.Principal{Kind: access.PrincipalServiceCredential, ID: "cred"}
	ctx := access.WithCaller(context.Background(), access.Reader{WorkspaceID: "ws", Principal: bot})
	if _, ok := access.GranteeFrom(ctx); ok {
		t.Fatal("a reader is a grantee")
	}
	if p, ok := access.PrincipalFrom(ctx); !ok || p != bot {
		t.Fatalf("a reader's principal: %+v, %v", p, ok)
	}
	ada := access.Principal{Kind: access.PrincipalUser, ID: "ada"}
	if p, ok := access.PrincipalFrom(access.WithCaller(context.Background(), access.Grantee{WorkspaceID: "ws", Principal: ada})); !ok || p != ada {
		t.Fatalf("a grantee's principal: %+v, %v", p, ok)
	}
	if _, ok := access.PrincipalFrom(context.Background()); ok {
		t.Fatal("the host's caller has a principal")
	}
}

// A reader is admitted exactly where a grantee is, but to workflows: it
// reads, asks and talks to Founder, and so never writes what a grantee
// can't.
func TestReadersAdmitted(t *testing.T) {
	for _, m := range methods() {
		rule := access.RuleOf(m)
		if want := rule == access.Workspace || rule == access.Ontology; access.ReaderAdmits(m) != want {
			t.Errorf("%s: a reader admitted %v, its rule %v", m, !want, rule)
		}
		if access.ReaderAdmits(m) && !access.GranteeAdmits(m) {
			t.Errorf("%s admits a reader, not a grantee", m)
		}
	}
	for _, m := range []string{"", foundryv1.FoundryService_StartFoundryWorkflowRun_FullMethodName, foundryv1.FoundryService_CreateFoundryLoad_FullMethodName,
		foundryv1.FoundryService_ExecuteFoundryAgentAction_FullMethodName, foundryv1.FoundryService_UpdateFoundrySlack_FullMethodName} {
		if access.ReaderAdmits(m) {
			t.Errorf("%q admits a reader", m)
		}
	}
}

func ExampleReaderAdmits() {
	fmt.Println(access.ReaderAdmits(foundryv1.FoundryService_AskFoundryQuestion_FullMethodName),
		access.ReaderAdmits(foundryv1.FoundryService_SetFoundryAccessGrants_FullMethodName))
	// Output: true false
}

func ExampleParsePrincipalKind() {
	k, err := access.ParsePrincipalKind("team")
	fmt.Println(k == access.PrincipalTeam, err)
	// Output: true <nil>
}

func ExampleRuleOf() {
	fmt.Println(access.RuleOf(foundryv1.FoundryService_DeleteFoundryOntology_FullMethodName) == access.Deny)
	// Output: true
}

func ExampleGrantee_Principals() {
	g := access.Grantee{WorkspaceID: "ws", Principal: access.Principal{Kind: access.PrincipalUser, ID: "ada"}, Teams: []string{"finance"}}
	for _, p := range g.Principals() {
		fmt.Println(p.Kind, p.ID)
	}
	// Output:
	// user ada
	// team finance
}
