package api

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	directoryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/directory/v1"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// auditedServices are the services whose every method the catalog names.
var auditedServices = []*grpc.ServiceDesc{
	&foundryv1.FoundryService_ServiceDesc,
	&foundryv1.FoundryEventsService_ServiceDesc,
	&directoryv1.DirectoryService_ServiceDesc,
}

// auditMethods is every method of auditedServices, by full name.
func auditMethods(t *testing.T) map[string]protoreflect.MethodDescriptor {
	t.Helper()
	out := map[string]protoreflect.MethodDescriptor{}
	for _, desc := range auditedServices {
		for _, m := range desc.Methods {
			name := "/" + desc.ServiceName + "/" + m.MethodName
			md, err := methodDescriptor(name)
			if err != nil {
				t.Fatal(err)
			}
			out[name] = md
		}
		if len(desc.Streams) > 0 {
			t.Fatalf("%s streams, which the hook doesn't see", desc.ServiceName)
		}
	}
	return out
}

// entries is the catalog's entries, by method.
func entries() map[string]auditEntry {
	out := map[string]auditEntry{}
	for method, d := range auditCatalog {
		if e, ok := d.(auditEntry); ok {
			out[method] = e
		}
	}
	return out
}

// Every method served is in the catalog, and the catalog names nothing
// else: a new method fails here until it is recorded or skipped.
func TestEveryMethodIsCatalogued(t *testing.T) {
	served := auditMethods(t)
	for method := range served {
		if auditCatalog[method] == nil {
			t.Errorf("%s isn't in the audit catalog", method)
		}
	}
	for method := range auditCatalog {
		if served[method] == nil {
			t.Errorf("the audit catalog names %s, which no service serves", method)
		}
	}
	if len(served) != 246 || len(entries()) != 131 {
		t.Errorf("%d methods, %d recorded: update the counts with the catalog", len(served), len(entries()))
	}
}

// auditPinnedSkips are the methods that aren't reads and aren't recorded,
// with why: a change to the list is a decision.
var auditPinnedSkips = map[string]auditSkipReason{
	foundryv1.FoundryService_TestConnector_FullMethodName:                       skipReadLike,
	foundryv1.FoundryService_ReadFoundryGraph_FullMethodName:                    skipReadLike,
	foundryv1.FoundryService_PreviewFoundryDashboardTile_FullMethodName:         skipReadLike,
	foundryv1.FoundryService_DetectFoundryAIDefault_FullMethodName:              skipReadLike,
	foundryv1.FoundryService_PreviewFoundryAccessChange_FullMethodName:          skipReadLike,
	foundryv1.FoundryService_PreviewFoundrySlackLink_FullMethodName:             skipReadLike,
	directoryv1.DirectoryService_ExecuteDatabaseReadQuery_FullMethodName:        skipReadLike,
	foundryv1.FoundryService_ResearchFoundryCompany_FullMethodName:              skipDraft,
	foundryv1.FoundryService_DraftFoundryGoal_FullMethodName:                    skipDraft,
	foundryv1.FoundryService_AdviseOntologyPlan_FullMethodName:                  skipDraft,
	foundryv1.FoundryEventsService_SendFoundryEvents_FullMethodName:             skipPieceSend,
	foundryv1.FoundryService_UpdateFoundryAgentThread_FullMethodName:            skipPersonal,
	foundryv1.FoundryService_CreateFoundryAgentThreadGroup_FullMethodName:       skipPersonal,
	foundryv1.FoundryService_UpdateFoundryAgentThreadGroup_FullMethodName:       skipPersonal,
	foundryv1.FoundryService_DeleteFoundryAgentThreadGroup_FullMethodName:       skipPersonal,
	foundryv1.FoundryService_SetFoundryAgentThreadSettings_FullMethodName:       skipPersonal,
	foundryv1.FoundryService_CloseFoundryGmailDraft_FullMethodName:              skipPersonal,
	foundryv1.FoundryEventsService_CallFoundryGateway_FullMethodName:            skipInternalDoor,
	foundryv1.FoundryEventsService_CreateFoundryReminder_FullMethodName:         skipInternalDoor,
	foundryv1.FoundryEventsService_StopFoundryReminders_FullMethodName:          skipInternalDoor,
	foundryv1.FoundryEventsService_ReceiveSlackRequest_FullMethodName:           skipInternalDoor,
	foundryv1.FoundryEventsService_RecordFoundrySlackFeedGaps_FullMethodName:    skipInternalDoor,
	foundryv1.FoundryEventsService_RedeemFoundryRelayCode_FullMethodName:        skipInternalDoor,
	foundryv1.FoundryEventsService_ClaimFoundryRelayDeliveries_FullMethodName:   skipInternalDoor,
	foundryv1.FoundryEventsService_CallSlackForRelay_FullMethodName:             skipInternalDoor,
	foundryv1.FoundryEventsService_StartFoundryRelaySlackInstall_FullMethodName: skipInternalDoor,
	foundryv1.FoundryEventsService_RevokeFoundryRelayToken_FullMethodName:       skipInternalDoor,
	directoryv1.DirectoryService_DeleteWorkspace_FullMethodName:                 skipWorkspaceGone,
}

// Every GET is a read, but the export, which is recorded once; every
// other HTTP method is recorded or a pinned skip; and a method without
// HTTP (an internal door) is skipped.
func TestHTTPVerbsMatch(t *testing.T) {
	for method, md := range auditMethods(t) {
		rule, _ := proto.GetExtension(md.Options(), annotations.E_Http).(*annotations.HttpRule)
		d := auditCatalog[method]
		skip, skipped := d.(auditSkip)
		switch {
		case rule == nil:
			if !skipped {
				t.Errorf("%s has no HTTP route and is recorded", method)
			}
		case rule.GetGet() != "":
			if method == foundryv1.FoundryService_ExportFoundryAuditEvents_FullMethodName {
				if _, ok := d.(auditEntry); !ok {
					t.Errorf("the export isn't recorded")
				}
				continue
			}
			if !skipped || skip.reason != skipRead {
				t.Errorf("%s is a GET and isn't skipped as a read: %#v", method, d)
			}
		default:
			if skipped && skip.reason == skipRead {
				t.Errorf("%s changes things (%v) and is skipped as a read", method, rule)
			}
		}
		if skipped && skip.reason != skipRead && auditPinnedSkips[method] != skip.reason {
			t.Errorf("%s is skipped for %d, which the pinned list doesn't say", method, skip.reason)
		}
	}
	for method, reason := range auditPinnedSkips {
		if skip, ok := auditCatalog[method].(auditSkip); !ok || skip.reason != reason {
			t.Errorf("pinned skip %s is %#v", method, auditCatalog[method])
		}
	}
}

// Every entry's paths are bound, to the leaves their use takes, and no
// kept value is a denied field; nothing is excepted from the denied names.
func TestPathsResolve(t *testing.T) {
	if len(auditKeepAllowed) != 0 {
		t.Fatalf("kept values excepted from the denied names: %v", auditKeepAllowed)
	}
	for method, e := range entries() {
		if e.workspace.kind == pathNone || e.id.kind == pathNone {
			t.Errorf("%s names no workspace or resource id", method)
		}
		for _, p := range append([]auditPath{e.workspace, e.id, e.name, e.ontology, e.count}, e.keep...) {
			switch p.kind {
			case pathField:
				if p.leaf == nil {
					t.Errorf("%s: %s isn't bound", method, p.dotted)
				}
			case pathCase:
				if p.oneof == nil {
					t.Errorf("%s: case %s isn't bound", method, p.dotted)
				}
			case pathNone, pathBefore, pathStage, pathWorkspace:
			}
		}
		for _, p := range e.keep {
			if p.denied() {
				t.Errorf("%s keeps %s", method, p.key())
			}
		}
		if e.only != nil && method != foundryv1.FoundryService_ExportFoundryAuditEvents_FullMethodName &&
			method != foundryv1.FoundryService_SendFoundryGmailDraft_FullMethodName {
			t.Errorf("%s records only some calls", method)
		}
	}
}

// What resolve refuses, each with the rule it breaks.
func TestResolveRefuses(t *testing.T) {
	create := foundryv1.FoundryService_CreateConnector_FullMethodName
	base := auditEntry{action: audit.ActionConnectorCreated, durability: afterSuccess, resource: audit.ResourceTypeConnector, id: rs("connector.id")}
	with := func(f func(*auditEntry)) auditEntry {
		e := base
		f(&e)
		return e
	}
	for name, tc := range map[string]struct {
		method string
		entry  auditEntry
		want   string
	}{
		"no such method":      {"/helix.foundry.v1.FoundryService/Nope", base, "names no method"},
		"no service":          {"/helix.foundry.v1.Nope/CreateConnector", base, "not found"},
		"not a service":       {"/helix.foundry.v1.Connector/Name", base, "names no service"},
		"no full method name": {"CreateConnector", base, "no full method name"},
		"a system action":     {create, with(func(e *auditEntry) { e.action = audit.ActionLoadEnded }), "no API action"},
		"no action":           {create, with(func(e *auditEntry) { e.action = audit.ActionUnspecified }), "no API action"},
		"no resource type":    {create, with(func(e *auditEntry) { e.resource = 0 }), "resource type"},
		"no durability":       {create, with(func(e *auditEntry) { e.durability = 0 }), "durability"},
		"no resource id":      {create, with(func(e *auditEntry) { e.id = auditPath{} }), "resource id can't come"},
		"a name of a case":    {create, with(func(e *auditEntry) { e.name = rqCase("config.kind") }), "resource name can't come"},
		"a missing field":     {create, with(func(e *auditEntry) { e.name = rs("connector.nope") }), `has no field "nope"`},
		"a missing hop":       {create, with(func(e *auditEntry) { e.name = rs("nope.name") }), `no singular message field "nope"`},
		"a repeated hop":      {create, with(func(e *auditEntry) { e.name = rs("connector.tables.name") }), `no singular message field "tables"`},
		"a scalar hop":        {create, with(func(e *auditEntry) { e.name = rq("name.x") }), `no singular message field "name"`},
		"a non-string id":     {create, with(func(e *auditEntry) { e.id = rs("connector.created_at") }), "isn't a singular string"},
		"a missing oneof":     {create, with(func(e *auditEntry) { e.keep = []auditPath{rqCase("config.nope")} }), `has no oneof "nope"`},
		"a synthetic oneof":   {foundryv1.FoundryService_UpdateConnector_FullMethodName, with(func(e *auditEntry) { e.keep = []auditPath{rqCase("_name")} }), `has no oneof "_name"`},
		"a kept message":      {create, with(func(e *auditEntry) { e.keep = []auditPath{rs("connector.last_sync")} }), "ConnectorSync message"},
		"a kept repeated":     {create, with(func(e *auditEntry) { e.keep = []auditPath{rs("connector.tables")} }), "is repeated"},
		"a kept config":       {create, with(func(e *auditEntry) { e.keep = []auditPath{rq("config")} }), "message"},
		"a kept denied name":  {foundryv1.FoundryService_CreateFoundryEventSourceToken_FullMethodName, with(func(e *auditEntry) { e.keep = []auditPath{rs("secret")} }), "whose name is denied"},
		"a kept bytes": {directoryv1.DirectoryService_ExecuteDatabaseReadQuery_FullMethodName,
			with(func(e *auditEntry) { e.keep = []auditPath{rq("query_json")} }), `"query_json" is bytes`},
		"a count of a scalar":   {create, with(func(e *auditEntry) { e.count = rq("name") }), "which isn't repeated"},
		"a count of a case":     {create, with(func(e *auditEntry) { e.count = rqCase("config.kind") }), "a count of a case"},
		"a count from a store":  {create, with(func(e *auditEntry) { e.count = fromStore }), "count can't come"},
		"a kept store value":    {create, with(func(e *auditEntry) { e.keep = []auditPath{fromStore} }), "kept value can't come"},
		"a changed nothing":     {create, with(func(e *auditEntry) { e.changed = []string{"nope"} }), `no field "nope" to name as changed`},
		"no name to read":       {create, with(func(e *auditEntry) { e.resource = audit.ResourceTypeLoad; e.name = readBefore }), "no name of a load"},
		"a stage after":         {create, with(func(e *auditEntry) { e.id = fromStore }), "stages only an inTx"},
		"a response in a tx":    {create, with(func(e *auditEntry) { e.durability = inTx }), "reads the response's connector.id"},
		"an ontology of a case": {create, with(func(e *auditEntry) { e.ontology = rqCase("config.kind") }), "ontology can't come"},
	} {
		_, err := tc.entry.resolved(tc.method)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, tc.want)
		}
	}
	// A map is no leaf of any use.
	fields := (&foundryv1.FoundryAuditEvent{}).ProtoReflect().Descriptor().Fields().ByName("fields")
	for _, use := range []auditUse{useString, useKeep, useCount} {
		if err := checkLeaf(fields, "fields", use); err == nil || !strings.Contains(err.Error(), "is a map") {
			t.Errorf("a map as %d: %v", use, err)
		}
	}
}

// buildAuditCatalog refuses a method named twice, one no service has, and
// an entry that doesn't resolve.
func TestBuildAuditCatalogPanics(t *testing.T) {
	create := foundryv1.FoundryService_CreateConnector_FullMethodName
	entry := auditEntry{action: audit.ActionConnectorCreated, durability: afterSuccess, resource: audit.ResourceTypeConnector, id: rs("connector.id")}
	for name, build := range map[string]func(){
		"twice": func() {
			buildAuditCatalog(map[string]auditEntry{create: entry}, map[auditSkipReason][]string{skipRead: {create}})
		},
		"unserved": func() {
			buildAuditCatalog(nil, map[auditSkipReason][]string{skipRead: {"/helix.foundry.v1.FoundryService/Nope"}})
		},
		"unresolved": func() {
			buildAuditCatalog(map[string]auditEntry{create: {action: audit.ActionConnectorCreated}}, nil)
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			build()
		}()
	}
	got := buildAuditCatalog(map[string]auditEntry{create: entry}, nil)
	if e, ok := got[create].(auditEntry); !ok || e.workspace.leaf == nil {
		t.Fatalf("%#v", got)
	}
}

// auditSecuritySet is the methods whose events commit with their change:
// access, keys, members, sign-ins and secrets, AI and enrichment settings,
// public links, Slack and its relay, and Founder's helpers.
var auditSecuritySet = []string{
	foundryv1.FoundryService_CreateConnector_FullMethodName,
	foundryv1.FoundryService_UpdateConnector_FullMethodName,
	foundryv1.FoundryService_DeleteConnector_FullMethodName,
	foundryv1.FoundryService_FinishConnectorSignIn_FullMethodName,
	foundryv1.FoundryService_CreateFoundryEventSourceToken_FullMethodName,
	foundryv1.FoundryService_RevokeFoundryEventSourceToken_FullMethodName,
	foundryv1.FoundryService_CreateFoundryAgentHostPairing_FullMethodName,
	foundryv1.FoundryService_RevokeFoundryAgentHost_FullMethodName,
	foundryv1.FoundryService_PublishFoundryDashboard_FullMethodName,
	foundryv1.FoundryService_UnpublishFoundryDashboard_FullMethodName,
	foundryv1.FoundryService_UpdateFoundryDashboardSettings_FullMethodName,
	foundryv1.FoundryService_UpdateFoundryEnrichment_FullMethodName,
	foundryv1.FoundryService_UpdateFoundryAI_FullMethodName,
	foundryv1.FoundryService_SetFoundryAccessGrants_FullMethodName,
	foundryv1.FoundryService_SetFoundryMemberRestricted_FullMethodName,
	foundryv1.FoundryService_CreateFoundryTeam_FullMethodName,
	foundryv1.FoundryService_UpdateFoundryTeam_FullMethodName,
	foundryv1.FoundryService_DeleteFoundryTeam_FullMethodName,
	foundryv1.FoundryService_FinishFoundrySlackInstall_FullMethodName,
	foundryv1.FoundryService_DisconnectFoundrySlack_FullMethodName,
	foundryv1.FoundryService_UpdateFoundrySlack_FullMethodName,
	foundryv1.FoundryService_CreateFoundrySlackLink_FullMethodName,
	foundryv1.FoundryService_DeleteFoundrySlackLink_FullMethodName,
	foundryv1.FoundryService_SetFoundrySlackAccess_FullMethodName,
	foundryv1.FoundryService_StartFoundryRelayLink_FullMethodName,
	foundryv1.FoundryService_CompleteFoundryRelayLink_FullMethodName,
	foundryv1.FoundryService_UpdateFoundryRelay_FullMethodName,
	foundryv1.FoundryService_UnlinkFoundryRelay_FullMethodName,
	foundryv1.FoundryService_AuthorizeFoundryRelayLink_FullMethodName,
	foundryv1.FoundryService_RevokeFoundryRelayLink_FullMethodName,
	foundryv1.FoundryService_FinishFoundrySlackUserSearch_FullMethodName,
	foundryv1.FoundryService_DeleteFoundrySlackUserSearch_FullMethodName,
	foundryv1.FoundryService_FinishFoundryGmail_FullMethodName,
	foundryv1.FoundryService_DeleteFoundryGmail_FullMethodName,
	foundryv1.FoundryService_SendFoundryGmailDraft_FullMethodName,
	directoryv1.DirectoryService_CreateServiceCredential_FullMethodName,
	directoryv1.DirectoryService_RevokeServiceCredential_FullMethodName,
	directoryv1.DirectoryService_InviteWorkspaceMember_FullMethodName,
	directoryv1.DirectoryService_RevokeWorkspaceInvitation_FullMethodName,
	directoryv1.DirectoryService_RemoveWorkspaceMember_FullMethodName,
	directoryv1.DirectoryService_UpdateMemberRole_FullMethodName,
}

// The entries whose events commit inside their change's transaction are
// exactly the security set; only they stage, and none reads the response.
func TestTxEntriesAreSecuritySet(t *testing.T) {
	var got []string
	for method, e := range entries() {
		if e.durability == inTx {
			got = append(got, method)
		}
	}
	want := slices.Clone(auditSecuritySet)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("inTx entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(want) != 41 {
		t.Fatalf("%d in the security set", len(want))
	}
}

// Every action is recorded by some entry, or is a worker's (System) or
// only a host's (Host), and then no entry's.
func TestEveryActionUsed(t *testing.T) {
	used := map[audit.Action]bool{}
	for _, e := range entries() {
		used[e.action] = true
	}
	for _, a := range audit.Actions() {
		switch {
		case a.System() && used[a]:
			t.Errorf("%s is a worker's and an API entry's", a.Key())
		case a.Host() && used[a]:
			t.Errorf("%s is only a host's and an API entry's", a.Key())
		case !a.System() && !a.Host() && !used[a]:
			t.Errorf("no entry records %s", a.Key())
		}
	}
}

// Package audit's closed sets and their proto enums map one to one, every
// value both ways; a proto value the set lacks reads as Unspecified.
func TestAuditEnumsMatchProto(t *testing.T) {
	check := func(name string, members []int, toProto func(int) int32, fromProto func(int32) int, names map[string]int32) {
		t.Helper()
		if len(members) != len(names)-1 {
			t.Errorf("%s: %d values in Go, %d in proto (with UNSPECIFIED)", name, len(members), len(names))
		}
		for _, v := range members {
			p := toProto(v)
			if p == 0 || fromProto(p) != v {
				t.Errorf("%s: %d maps to %d and back to %d", name, v, p, fromProto(p))
			}
		}
		for protoName, p := range names {
			if p == 0 {
				continue
			}
			if v := fromProto(p); v == 0 || toProto(v) != p {
				t.Errorf("%s: %s maps to %d", name, protoName, v)
			}
		}
		if fromProto(1<<20) != 0 || toProto(0) != 0 {
			t.Errorf("%s: unknown values map to something", name)
		}
	}
	check("action", ints(audit.Actions()), func(v int) int32 { return int32(auditActions.proto(audit.Action(v))) },
		func(p int32) int { return int(auditActions.from(foundryv1.FoundryAuditAction(p))) }, foundryv1.FoundryAuditAction_value)
	check("area", ints(audit.Areas()), func(v int) int32 { return int32(auditAreas.proto(audit.Area(v))) },
		func(p int32) int { return int(auditAreas.from(foundryv1.FoundryAuditArea(p))) }, foundryv1.FoundryAuditArea_value)
	check("resource type", ints(audit.ResourceTypes()), func(v int) int32 { return int32(auditResourceTypes.proto(audit.ResourceType(v))) },
		func(p int32) int { return int(auditResourceTypes.from(foundryv1.FoundryAuditResourceType(p))) }, foundryv1.FoundryAuditResourceType_value)
	check("actor kind", ints(audit.ActorKinds()), func(v int) int32 { return int32(auditActorKinds.proto(audit.ActorKind(v))) },
		func(p int32) int { return int(auditActorKinds.from(foundryv1.FoundryAuditActorKind(p))) }, foundryv1.FoundryAuditActorKind_value)
	check("source", ints(audit.Sources()), func(v int) int32 { return int32(auditSources.proto(audit.Source(v))) },
		func(p int32) int { return int(auditSources.from(foundryv1.FoundryAuditSource(p))) }, foundryv1.FoundryAuditSource_value)
	check("worker", ints(audit.Workers()), func(v int) int32 { return int32(auditWorkers.proto(audit.Worker(v))) },
		func(p int32) int { return int(auditWorkers.from(foundryv1.FoundryAuditWorker(p))) }, foundryv1.FoundryAuditWorker_value)

	defer func() {
		if recover() == nil {
			t.Fatal("a key without a proto value maps")
		}
	}()
	newAuditEnum[audit.Area, foundryv1.FoundryAuditArea]("FOUNDRY_AUDIT_AREA_", map[string]int32{}, audit.Areas(), audit.Area.Key)
}

func ints[T ~uint8 | ~uint16](values []T) []int {
	out := make([]int, len(values))
	for i, v := range values {
		out[i] = int(v)
	}
	return out
}

// sentinels fills every string of a message with a value of its own, and
// remembers where each went.
type sentinels struct {
	rnd *rand.Rand
	// at is each value's side, dotted path ("[]" for a repeated field's
	// element) and leaf name.
	at map[string]sentinelAt
}

type sentinelAt struct {
	path string
	leaf protoreflect.Name
}

// fill sets every string field of m, at most depth messages down, and one
// member of each oneof, chosen at random; prefix is m's path.
func (s *sentinels) fill(m protoreflect.Message, prefix string, depth int) {
	if depth == 0 {
		return
	}
	md := m.Descriptor()
	chosen := map[protoreflect.FullName]protoreflect.FieldDescriptor{}
	for i := range md.Oneofs().Len() {
		o := md.Oneofs().Get(i)
		if !o.IsSynthetic() {
			chosen[o.FullName()] = o.Fields().Get(s.rnd.IntN(o.Fields().Len()))
		}
	}
	for i := range md.Fields().Len() {
		fd := md.Fields().Get(i)
		if o := fd.ContainingOneof(); o != nil && !o.IsSynthetic() && chosen[o.FullName()] != fd {
			continue
		}
		path := strings.TrimPrefix(prefix+"."+string(fd.Name()), ".")
		switch {
		case fd.IsMap():
		case fd.Cardinality() == protoreflect.Repeated && fd.Kind() == protoreflect.StringKind:
			m.Mutable(fd).List().Append(protoreflect.ValueOfString(s.value(path+"[]", fd)))
		case fd.Cardinality() == protoreflect.Repeated && fd.Kind() == protoreflect.MessageKind:
			list := m.Mutable(fd).List()
			el := list.NewElement()
			s.fill(el.Message(), path+"[]", depth-1)
			list.Append(el)
		case fd.Kind() == protoreflect.StringKind:
			m.Set(fd, protoreflect.ValueOfString(s.value(path, fd)))
		case fd.Kind() == protoreflect.MessageKind:
			s.fill(m.Mutable(fd).Message(), path, depth-1)
		}
	}
}

func (s *sentinels) value(path string, fd protoreflect.FieldDescriptor) string {
	v := fmt.Sprintf("S%dX", len(s.at))
	s.at[v] = sentinelAt{path: path, leaf: fd.Name()}
	return v
}

// No event keeps a value from a field its entry doesn't name, or from any
// field whose name is denied: every string of every request and response,
// with oneofs' members chosen at random, is a sentinel, and only the
// entry's own paths' show in the event.
func TestNoSecretKept(t *testing.T) {
	methods := auditMethods(t)
	found := 0
	for round := range 25 {
		rnd := rand.New(rand.NewPCG(uint64(round), 7))
		for method, e := range entries() {
			md := methods[method]
			s := &sentinels{rnd: rnd, at: map[string]sentinelAt{}}
			req := newMessage(t, md.Input())
			resp := newMessage(t, md.Output())
			s.fill(req.ProtoReflect(), "rq", 5)
			s.fill(resp.ProtoReflect(), "rs", 5)

			p := audit.NewPending(e.event(audit.User{ID: "user-1", Source: audit.UserApp}, req.ProtoReflect()), e.fill)
			if err := p.Update(func(ev *audit.Event) { e.apply(ev, response, resp.ProtoReflect()) }); err != nil {
				t.Fatalf("%s: %v", method, err)
			}
			ev := p.Event()

			named := map[string]bool{}
			for _, path := range append([]auditPath{e.workspace, e.id, e.name, e.ontology}, e.keep...) {
				if path.kind == pathField {
					named[path.key()] = true
				}
			}
			seen := []string{ev.WorkspaceID, ev.Resource.ID, ev.Resource.Name, ev.OntologyID}
			for _, v := range ev.Details.Fields {
				seen = append(seen, v)
			}
			seen = append(seen, ev.Details.IDs...)
			seen = append(seen, ev.Details.Changed...)
			for _, v := range seen {
				at, ok := s.at[v]
				if !ok {
					continue
				}
				found++
				if !named[at.path] {
					t.Errorf("round %d, %s: the event holds %s, which its entry doesn't name", round, method, at.path)
				}
				if auditDenied[strings.ToLower(string(at.leaf))] {
					t.Errorf("round %d, %s: the event holds %s, whose name is denied", round, method, at.path)
				}
			}
			for k := range ev.Details.Fields {
				if _, ok := s.at[k]; ok {
					t.Errorf("%s: a kept value's key is a sentinel", method)
				}
			}
		}
	}
	// The entries' own paths do show, so the test sees what it looks for.
	if found < 25*len(entries()) {
		t.Fatalf("only %d sentinels in %d rounds' events", found, 25)
	}
}
