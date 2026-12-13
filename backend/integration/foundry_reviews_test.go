package integration

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// reviewsBackend answers list_reviews with one review of each kind.
type reviewsBackend struct {
	foundryv1.FoundryServiceClient
	got *foundryv1.ListFoundryReviewsRequest
}

func (b *reviewsBackend) ListFoundryReviews(_ context.Context, r *foundryv1.ListFoundryReviewsRequest, _ ...grpc.CallOption) (*foundryv1.ListFoundryReviewsResponse, error) {
	b.got = r
	confidence := 0.4
	return &foundryv1.ListFoundryReviewsResponse{LoadId: "load-1", NextPageToken: "load-1:50", Reviews: []*foundryv1.FoundryReview{
		{ReviewKey: "r-resolve", Reason: "unresolved", Settle: foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RESOLVE, Type: "Customer", DocId: "doc-a",
			NormName: "globexx", Candidates: []string{"scus_1"}, Quote: "Globexx", Span: &foundryv1.FoundryReviewSpan{Section: 1, Start: 4, End: 11}, Confidence: &confidence,
			Entities: []*foundryv1.FoundryReviewEntity{{Type: "Customer", EntityKey: "scus_1", Name: "Globex"}, {Type: "Person", NormName: "ada"}}},
		{ReviewKey: "r-prop", Reason: "prop_conflict", Settle: foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_PROP, Type: "Customer", EntityKey: "scus_1", Prop: "seats",
			Values: []*foundryv1.FoundryReviewValue{{ValueJson: "12345678901234567890", DocId: "doc-b"}, {ValueJson: "not json"}, {ValueJson: `"GBP"`, Quote: "in GBP"}}},
		{ReviewKey: "r-held", Reason: "low_confidence", Settle: foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE, Link: "promised_to",
			StatementJson: `{"subject":{}}`, StatementHash: strings.Repeat("a", 64)},
		{ReviewKey: "r-other", Reason: "no_link"},
		{ReviewKey: "r-two", Reason: "conflict", Settle: foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE, Link: "promised_to",
			StatementJson: `{"subject":{}}`, StatementHash: strings.Repeat("b", 64), NotApprovable: "two_readings"},
		{ReviewKey: "r-row", Reason: "row_dangling", Row: &foundryv1.FoundryReviewRow{Kind: "fact", SourceId: "src_orders", Mapping: "orders", RowKey: "7",
			WaitsFor: &foundryv1.FoundryReviewEntity{Type: "Company", NormName: "helio"}, Link: "operated_by",
			Subject: &foundryv1.FoundryReviewEntity{Type: "Plane", EntityKey: "sN123AB"}, Object: &foundryv1.FoundryReviewEntity{Type: "Company", NormName: "helio"}}},
		{ReviewKey: "r-row-prop", Reason: "row_prop_conflict", Row: &foundryv1.FoundryReviewRow{Kind: "prop", SourceId: "src_orders", Mapping: "orders", RowKey: "8",
			WaitsFor: &foundryv1.FoundryReviewEntity{Type: "Plane", EntityKey: "sN123AB"}, Prop: "seats", ValueJson: "12345678901234567890"}},
		{ReviewKey: "r-row-profile", Reason: "row_prop_conflict", Row: &foundryv1.FoundryReviewRow{Kind: "prop", SourceId: "foundry_enrichment", Mapping: "enrichment_people", Prop: "title"}},
		{ReviewKey: "r-unsure", Reason: "attribute_low_confidence", Type: "Company", DocId: "doc-c", Quote: "founded in 2019", EntityKey: "scom_1", Prop: "founded",
			Values: []*foundryv1.FoundryReviewValue{{ValueJson: `"2019"`, DocId: "doc-c", Quote: "founded in 2019"}}},
	}}, nil
}

func TestListFoundryReviewsTool(t *testing.T) {
	b := &reviewsBackend{}
	s := &Service{Foundry: b, FoundryURL: "http://localhost:3000"}
	out := called(t, s, toolFoundryListReviews, map[string]any{"workspace_id": "ws1", "ontology_id": "ont1", "review_keys": []string{"r-resolve"}})
	assert.True(t, proto.Equal(b.got, &foundryv1.ListFoundryReviewsRequest{WorkspaceId: "ws1", OntologyId: "ont1", ReviewKeys: []string{"r-resolve"}}))
	assert.Equal(t, contentTrustUntrusted, out["content_trust"])
	assert.Equal(t, "load-1", out["load_id"])
	assert.Equal(t, "load-1:50", out["next_page_token"])
	reviews := out["reviews"].([]any)
	require.Len(t, reviews, 9)
	resolve := reviews[0].(map[string]any)
	assert.Equal(t, "resolve", resolve["settle"])
	assert.Equal(t, []any{"scus_1"}, resolve["candidates"])
	assert.EqualValues(t, 1, resolve["section"])
	assert.EqualValues(t, 11, resolve["end"])
	assert.EqualValues(t, 0.4, resolve["confidence"])
	assert.Equal(t, []any{map[string]any{"type": "Customer", "entity_key": "scus_1", "name": "Globex"}, map[string]any{"type": "Person", "norm_name": "ada"}},
		resolve["entities"], "the entities it concerns, by name")
	prop := reviews[1].(map[string]any)
	assert.Equal(t, "prop", prop["settle"])
	values := prop["values"].([]any)
	require.Len(t, values, 2, "a value that isn't JSON is left out")
	assert.Equal(t, map[string]any{"value": 12345678901234567890.0, "doc_id": "doc-b"}, values[0])
	assert.Equal(t, map[string]any{"value": "GBP", "quote": "in GBP"}, values[1])
	held := reviews[2].(map[string]any)
	assert.Equal(t, "release", held["settle"])
	assert.Equal(t, strings.Repeat("a", 64), held["statement_hash"])
	assert.Equal(t, `{"subject":{}}`, held["statement"])
	assert.Equal(t, "none", reviews[3].(map[string]any)["settle"])
	for _, r := range reviews[:4] {
		assert.NotContains(t, r, "not_approvable")
		assert.NotContains(t, r, "row")
	}
	// A held statement no approval is taken of says why, and still names the
	// decision its reject is.
	two := reviews[4].(map[string]any)
	assert.Equal(t, "two_readings", two["not_approvable"])
	assert.Equal(t, "release", two["settle"])
	// A table row's review: its reason, table, row and what it waits for, and
	// nothing a decision reads.
	plane := map[string]any{"type": "Plane", "entity_key": "sN123AB"}
	helio := map[string]any{"type": "Company", "norm_name": "helio"}
	assert.Equal(t, map[string]any{"review_key": "r-row", "reason": "row_dangling", "settle": "none", "row": map[string]any{
		"kind": "fact", "source_id": "src_orders", "mapping": "orders", "row_key": "7", "waits_for": helio, "link": "operated_by", "subject": plane, "object": helio}}, reviews[5])
	assert.Equal(t, map[string]any{"review_key": "r-row-prop", "reason": "row_prop_conflict", "settle": "none", "row": map[string]any{
		"kind": "prop", "source_id": "src_orders", "mapping": "orders", "row_key": "8", "waits_for": plane, "prop": "seats", "value": 12345678901234567890.0}}, reviews[6])
	assert.Equal(t, map[string]any{"review_key": "r-row-profile", "reason": "row_prop_conflict", "settle": "none", "row": map[string]any{
		"kind": "prop", "source_id": "foundry_enrichment", "mapping": "enrichment_people", "prop": "title"}}, reviews[7], "a profile's row keeps no key or value")
	// A property value held back for a person: no decision settles it, and
	// its values hold the one value its document stated.
	unsure := reviews[8].(map[string]any)
	assert.Equal(t, "none", unsure["settle"])
	assert.Equal(t, []any{map[string]any{"value": "2019", "doc_id": "doc-c", "quote": "founded in 2019"}}, unsure["values"])

	// Every digit of an integer is kept, as JSON writes it.
	review := FoundryReview(&foundryv1.FoundryReview{Values: []*foundryv1.FoundryReviewValue{{ValueJson: "12345678901234567890"}}})
	assert.Equal(t, "12345678901234567890", review.Values[0].Value.(interface{ String() string }).String())
	review = FoundryReview(&foundryv1.FoundryReview{Row: &foundryv1.FoundryReviewRow{ValueJson: "12345678901234567890"}})
	assert.Equal(t, "12345678901234567890", review.Row.Value.(interface{ String() string }).String())
	assert.Nil(t, FoundryReview(&foundryv1.FoundryReview{Row: &foundryv1.FoundryReviewRow{ValueJson: "not json"}}).Row.Value, "a value that isn't JSON is left out")

	// The tool says what a row's review and not_approvable are, and
	// settle_review that it refuses the release.
	tools, err := connect(t, s, everyTool()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolFoundryListReviews })
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, tools.Tools[i].Description, "A review of a table row (row) is listed too: no decision settles it, and left_for_review doesn't count it.")
	assert.Contains(t, tools.Tools[i].Description, "a property value held back for a person (attribute_low_confidence: scored under the bar, or its passage doesn't name whose value it is; no decision settles it, and values holds the value read)")
	schema := mustJSON(t, tools.Tools[i].OutputSchema)
	for _, want := range []string{`"not_approvable"`, "two_readings", `"row"`, `"waits_for"`, `"source_id"`, "row_dangling",
		"rejects every statement of the claim at that place", "the source's rows, its mapping, or the entity waits_for names change",
		"Of an attribute_low_confidence review (settle none): the one value its document stated", "only the values that differ from the row's"} {
		assert.Contains(t, schema, want)
	}
	i = slices.IndexFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolPrepareFoundry })
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, tools.Tools[i].Description+mustJSON(t, tools.Tools[i].InputSchema), "A release of a review whose not_approvable is set is refused")
}

// load_id reads a staged load's reviews.
func TestListFoundryReviewsToolLoad(t *testing.T) {
	b := &reviewsBackend{}
	s := &Service{Foundry: b, FoundryURL: "http://localhost:3000"}
	called(t, s, toolFoundryListReviews, map[string]any{"workspace_id": "ws1", "ontology_id": "ont1", "load_id": "load-s"})
	assert.True(t, proto.Equal(b.got, &foundryv1.ListFoundryReviewsRequest{WorkspaceId: "ws1", OntologyId: "ont1", LoadId: "load-s"}))
}

func TestListFoundryReviewsToolRefusals(t *testing.T) {
	b := &reviewsBackend{}
	s := &Service{Foundry: b, FoundryURL: "http://localhost:3000"}
	for name, args := range map[string]map[string]any{
		"no ontology":   {"workspace_id": "ws1"},
		"a bad id":      {"workspace_id": "ws1", "ontology_id": "a b"},
		"too many keys": {"workspace_id": "ws1", "ontology_id": "ont1", "review_keys": make([]string, 51)},
		"a long token":  {"workspace_id": "ws1", "ontology_id": "ont1", "page_token": strings.Repeat("1", 161)},
		"a bad load id": {"workspace_id": "ws1", "ontology_id": "ont1", "load_id": "../load"},
	} {
		result, err := connect(t, s, reader()).CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryListReviews, Arguments: args})
		require.NoError(t, err, name)
		assert.True(t, result.IsError, name)
	}
	assert.Nil(t, b.got, "nothing reached the backend")

	// The host authorizes it as the method it calls.
	var methods []string
	denied := reader()
	denied.Authorize = func(_ context.Context, _ any, _ Grant, m ...string) error {
		methods = append(methods, m...)
		return errCodeNotFound
	}
	result, err := connect(t, s, denied).CallTool(context.Background(), &mcp.CallToolParams{Name: toolFoundryListReviews,
		Arguments: map[string]any{"workspace_id": "ws1", "ontology_id": "ont1"}})
	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Equal(t, []string{"ListFoundryReviews"}, methods)
	assert.Nil(t, b.got)
}

// settle_review takes exactly one decision, each as the backend takes it.
func TestReviewChoice(t *testing.T) {
	hash := strings.Repeat("0f", 32)
	text, integer, negative, bad, plus, padded, number, yes := "GBP", "42", "-42", "4.2", "+42", "0042", 4.2, true
	for _, tc := range []struct {
		name     string
		decision ReviewDecisionPayload
		want     *foundryv1.FoundryReviewChoice
	}{
		{"an entity", ReviewDecisionPayload{Resolve: &ReviewResolvePayload{EntityKey: "scus_1"}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Resolve{
			Resolve: &foundryv1.FoundryResolveChoice{Target: &foundryv1.FoundryResolveChoice_EntityKey{EntityKey: "scus_1"}}}}},
		{"none", ReviewDecisionPayload{Resolve: &ReviewResolvePayload{NotInData: true}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Resolve{
			Resolve: &foundryv1.FoundryResolveChoice{Target: &foundryv1.FoundryResolveChoice_NotInData{NotInData: true}}}}},
		{"text", ReviewDecisionPayload{Prop: &PropValuePayload{Text: &text}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{
			Prop: &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Text{Text: text}}}}},
		{"an integer", ReviewDecisionPayload{Prop: &PropValuePayload{Integer: &integer}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{
			Prop: &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Integer{Integer: 42}}}}},
		{"a number", ReviewDecisionPayload{Prop: &PropValuePayload{Number: &number}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{
			Prop: &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Number{Number: number}}}}},
		{"a boolean", ReviewDecisionPayload{Prop: &PropValuePayload{Boolean: &yes}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{
			Prop: &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Boolean{Boolean: true}}}}},
		{"no value", ReviewDecisionPayload{Prop: &PropValuePayload{Null: true}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{
			Prop: &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Null{}}}}},
		{"a release", ReviewDecisionPayload{Release: &StatementPayload{StatementHash: hash}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Release{
			Release: &foundryv1.FoundryReleaseChoice{StatementHash: hash}}}},
		{"a reject", ReviewDecisionPayload{Reject: &StatementPayload{StatementHash: hash}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Reject{
			Reject: &foundryv1.FoundryRejectChoice{StatementHash: hash}}}},
		{"nothing", ReviewDecisionPayload{}, nil},
		{"two kinds", ReviewDecisionPayload{Resolve: &ReviewResolvePayload{NotInData: true}, Release: &StatementPayload{StatementHash: hash}}, nil},
		{"both resolves", ReviewDecisionPayload{Resolve: &ReviewResolvePayload{EntityKey: "k", NotInData: true}}, nil},
		{"an empty resolve", ReviewDecisionPayload{Resolve: &ReviewResolvePayload{}}, nil},
		{"two values", ReviewDecisionPayload{Prop: &PropValuePayload{Text: &text, Null: true}}, nil},
		{"no value given", ReviewDecisionPayload{Prop: &PropValuePayload{}}, nil},
		{"a negative integer", ReviewDecisionPayload{Prop: &PropValuePayload{Integer: &negative}}, &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{
			Prop: &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Integer{Integer: -42}}}}},
		{"a fraction as an integer", ReviewDecisionPayload{Prop: &PropValuePayload{Integer: &bad}}, nil},
		{"a plus sign", ReviewDecisionPayload{Prop: &PropValuePayload{Integer: &plus}}, nil},
		{"leading zeros", ReviewDecisionPayload{Prop: &PropValuePayload{Integer: &padded}}, nil},
		{"a short hash", ReviewDecisionPayload{Release: &StatementPayload{StatementHash: "ab"}}, nil},
		{"an upper-case hash", ReviewDecisionPayload{Reject: &StatementPayload{StatementHash: strings.ToUpper(hash)}}, nil},
	} {
		got, err := ReviewChoice(tc.decision)
		if tc.want == nil {
			assert.Error(t, err, tc.name)
			continue
		}
		require.NoError(t, err, tc.name)
		assert.True(t, proto.Equal(tc.want, got), tc.name)
	}
}

// decisionsBackend holds an ontology's saved decisions: it lists them by id and removes them.
type decisionsBackend struct {
	foundryv1.FoundryServiceClient
	decisions []*foundryv1.FoundryReviewDecision
	lists     []*foundryv1.ListFoundryReviewDecisionsRequest
	deletes   []*foundryv1.DeleteFoundryReviewDecisionRequest
	settles   int
	// reads are the ListFoundryReviews calls: preparing a settle makes none.
	reads int
}

func (b *decisionsBackend) ListFoundryReviewDecisions(_ context.Context, r *foundryv1.ListFoundryReviewDecisionsRequest, _ ...grpc.CallOption) (
	*foundryv1.ListFoundryReviewDecisionsResponse, error) {
	b.lists = append(b.lists, r)
	out := &foundryv1.ListFoundryReviewDecisionsResponse{}
	for _, d := range b.decisions {
		if slices.Contains(r.GetIds(), d.GetId()) {
			out.Decisions = append(out.Decisions, d)
		}
	}
	return out, nil
}

func (b *decisionsBackend) DeleteFoundryReviewDecision(_ context.Context, r *foundryv1.DeleteFoundryReviewDecisionRequest, _ ...grpc.CallOption) (
	*foundryv1.DeleteFoundryReviewDecisionResponse, error) {
	b.deletes = append(b.deletes, r)
	b.decisions = slices.DeleteFunc(b.decisions, func(d *foundryv1.FoundryReviewDecision) bool { return d.GetId() == r.GetId() })
	return &foundryv1.DeleteFoundryReviewDecisionResponse{}, nil
}

func (b *decisionsBackend) ListFoundryReviews(context.Context, *foundryv1.ListFoundryReviewsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryReviewsResponse, error) {
	b.reads++
	return &foundryv1.ListFoundryReviewsResponse{}, nil
}

func (b *decisionsBackend) SettleFoundryReview(_ context.Context, r *foundryv1.SettleFoundryReviewRequest, _ ...grpc.CallOption) (*foundryv1.FoundryReviewDecisionResponse, error) {
	b.settles++
	return &foundryv1.FoundryReviewDecisionResponse{Decision: &foundryv1.FoundryReviewDecision{Id: "dec-new", Kind: "resolve",
		EntityKey: proto.String(r.GetDecision().GetResolve().GetEntityKey())}}, nil
}

func decisionsService(b *decisionsBackend) *Service {
	return &Service{Foundry: b, Actions: FoundryClients{FoundryServiceClient: b}, Confirmations: &memConfirmations{}, FoundryURL: "https://foundry.example"}
}

const decisionsTarget = "ontology:workspace-1/ontology-1"

// remove_review_decision reads the decision by id, then deletes it once, for an owner or admin.
func TestRemoveReviewDecisionOperation(t *testing.T) {
	saved := func() *foundryv1.FoundryReviewDecision {
		return &foundryv1.FoundryReviewDecision{Id: "dec-1", Kind: "resolve", Type: "Customer", DocId: proto.String("doc-a"), NormName: proto.String("ada"),
			EntityKey: proto.String("scus_1"), Applied: &foundryv1.FoundryDecisionApplied{Status: "written"}}
	}
	b := &decisionsBackend{decisions: []*foundryv1.FoundryReviewDecision{saved()}}
	s := decisionsService(b)
	var grants []Grant
	var methods []string
	owner := manager()
	owner.Authorize = func(_ context.Context, req any, grant Grant, m ...string) error {
		grants, methods = append(grants, grant), append(methods, m...)
		if req.(interface{ GetWorkspaceId() string }).GetWorkspaceId() != "workspace-1" {
			return errCodeNotFound
		}
		return nil
	}
	session := connect(t, s, owner)
	args := func(payload map[string]any) map[string]any {
		return map[string]any{"operation": "remove_review_decision", "target": decisionsTarget, "payload": payload}
	}

	// The operation is offered, and says what each effect means.
	tools, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	i := slices.IndexFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == toolPrepareFoundry })
	require.GreaterOrEqual(t, i, 0)
	schema := mustJSON(t, tools.Tools[i].InputSchema)
	assert.Contains(t, schema, `"remove_review_decision"`)
	for _, effect := range []string{removalTakenBack, removalValueWithdrawn, removalKept, removalUnconfirmed, removalListedAgain, removalDropped} {
		assert.Contains(t, schema, effect+", ", "the payload's description names every effect")
	}
	assert.Contains(t, schema, "goes on linking the name in documents it reads later")
	assert.Contains(t, schema, "not_in_data stays settled in its document", "a kept resolve is not always a link")

	// A payload that isn't one decision's id is refused before anything is read.
	for name, payload := range map[string]map[string]any{
		"no id":         {},
		"an empty id":   {"decision_id": ""},
		"a bad id":      {"decision_id": "dec 1"},
		"a long id":     {"decision_id": strings.Repeat("d", maxFoundryDecisionIDBytes+1)},
		"another field": {"decision_id": "dec-1", "review_id": "r1"},
	} {
		_, refused := call(t, session, toolPrepareFoundry, args(payload))
		assert.Contains(t, refused, "remove_review_decision takes payload {decision_id}", name)
	}
	assert.Empty(t, b.lists)
	assert.Empty(t, grants, "nothing was authorized for a payload that isn't one")

	// An id the ontology doesn't hold: refused at prepare, saying where to list them.
	_, refused := call(t, session, toolPrepareFoundry, args(map[string]any{"decision_id": "dec-9"}))
	assert.Contains(t, refused, string(errCodeFailedPrecondition))
	assert.Contains(t, refused, "holds no saved review decision with that id")
	require.Len(t, b.lists, 1)
	assert.True(t, proto.Equal(&foundryv1.ListFoundryReviewDecisionsRequest{WorkspaceId: "workspace-1", OntologyId: "ontology-1", Ids: []string{"dec-9"}}, b.lists[0]),
		"by id, and with no withdraws: a withdraw is no saved decision")
	assert.Equal(t, []Grant{foundryUserOnly}, grants, "a person's alone, as settling is")
	assert.Equal(t, []string{"DeleteFoundryReviewDecision", "ListFoundryReviewDecisions"}, methods)

	// Another workspace's, a member who manages nothing, and a key: not found, nothing read.
	b.lists = nil
	_, refused = call(t, session, toolPrepareFoundry, map[string]any{"operation": "remove_review_decision", "target": "ontology:workspace-2/ontology-1",
		"payload": map[string]any{"decision_id": "dec-1"}})
	assert.Contains(t, refused, string(errCodeNotFound))
	plain := manager()
	plain.HasPermission = func(p Permission) bool { return p == PermissionWorkspaceRead || p == PermissionDatabaseQueryRead }
	_, err = s.ValidateFoundryOperation(context.Background(), plain, FoundryOperationInput{Operation: "remove_review_decision", Target: decisionsTarget,
		Payload: map[string]any{"decision_id": "dec-1"}})
	assert.ErrorIs(t, err, errCodeNotFound, "it is no member's operation")
	assert.False(t, memberOperations["remove_review_decision"])
	key := grantKey(PermissionDatabaseQueryWrite)
	key.Authorize = func(_ context.Context, _ any, grant Grant, _ ...string) error {
		if grant == foundryUserOnly {
			return errCodeNotFound
		}
		return nil
	}
	_, err = s.ValidateFoundryOperation(context.Background(), key, FoundryOperationInput{Operation: "remove_review_decision", Target: decisionsTarget,
		Payload: map[string]any{"decision_id": "dec-1"}})
	assert.ErrorIs(t, err, errCodeNotFound, "no key removes a person's decision")
	assert.Empty(t, b.lists)
	assert.Empty(t, b.deletes)

	// Prepared, it deletes nothing; executed, it deletes once, naming the workspace, ontology and id.
	removal := args(map[string]any{"decision_id": "dec-1"})
	prepared, refused := call(t, session, toolPrepareFoundry, removal)
	require.Empty(t, refused)
	assert.Equal(t, confirmationPayloadHash(foundryOperationPrefix+"remove_review_decision", decisionsTarget, []byte(`{"decision_id":"dec-1"}`)), prepared["payload_hash"],
		"the confirmation binds the id alone")
	assert.NotContains(t, prepared, "note")
	assert.Empty(t, b.deletes)
	// The choice changes under the same id before execute: what is removed is what stands then.
	b.decisions[0].EntityKey, b.decisions[0].Applied = proto.String("scus_2"), &foundryv1.FoundryDecisionApplied{Status: "pending"}
	removal["confirmation_id"], removal["confirmation_token"] = prepared["confirmation_id"], prepared["confirmation_token"]
	ran, refused := call(t, session, toolExecuteFoundry, removal)
	require.Empty(t, refused)
	require.Len(t, b.deletes, 1)
	assert.True(t, proto.Equal(&foundryv1.DeleteFoundryReviewDecisionRequest{WorkspaceId: "workspace-1", OntologyId: "ontology-1", Id: "dec-1"}, b.deletes[0]))
	assert.Equal(t, "remove_review_decision", ran["operation"])
	result := ran["result"].(map[string]any)
	assert.Equal(t, true, result["removed"])
	assert.Equal(t, "dec-1", result["decision_id"])
	assert.Equal(t, removalDropped, result["effect"], "read at execute, when its copy only waited")
	assert.Equal(t, "scus_2", result["decision"].(map[string]any)["entity_key"], "the decision as it stood when it was removed")

	// The confirmation is spent, and the decision is gone: neither runs again.
	_, refused = call(t, session, toolExecuteFoundry, removal)
	assert.NotEmpty(t, refused)
	assert.Len(t, b.deletes, 1)
}

// removalEffect says what the store's delete does with the current load's copy.
func TestRemovalEffect(t *testing.T) {
	applied := func(status string) *FoundryDecisionAppliedOutput {
		return &FoundryDecisionAppliedOutput{Status: status}
	}
	for name, c := range map[string]struct {
		decision FoundryReviewDecisionOutput
		effect   string
	}{
		"a release the load may have written":        {FoundryReviewDecisionOutput{Kind: "release", Applied: &FoundryDecisionAppliedOutput{Status: "written", TakesBack: true}}, removalTakenBack},
		"an unconfirmed release":                     {FoundryReviewDecisionOutput{Kind: "release", Applied: &FoundryDecisionAppliedOutput{Status: "unconfirmed", TakesBack: true}}, removalTakenBack},
		"a release the load refused":                 {FoundryReviewDecisionOutput{Kind: "release", Applied: applied("refused")}, removalDropped},
		"a release no load holds":                    {FoundryReviewDecisionOutput{Kind: "release"}, removalDropped},
		"a value the load was sent":                  {FoundryReviewDecisionOutput{Kind: "prop", Applied: applied("applied")}, removalValueWithdrawn},
		"a value waiting to be sent":                 {FoundryReviewDecisionOutput{Kind: "prop", Applied: applied("pending")}, removalValueWithdrawn},
		"a value the load doesn't hold":              {FoundryReviewDecisionOutput{Kind: "prop"}, removalDropped},
		"a reject":                                   {FoundryReviewDecisionOutput{Kind: "reject"}, removalListedAgain},
		"a resolve the load wrote":                   {FoundryReviewDecisionOutput{Kind: "resolve", Applied: applied("written")}, removalKept},
		"a resolve the load was made with":           {FoundryReviewDecisionOutput{Kind: "resolve", Applied: applied("")}, removalKept},
		"a resolve whose job failed":                 {FoundryReviewDecisionOutput{Kind: "resolve", Applied: applied("unconfirmed")}, removalUnconfirmed},
		"a resolve that waits":                       {FoundryReviewDecisionOutput{Kind: "resolve", Applied: applied("pending")}, removalDropped},
		"a resolve the load refused":                 {FoundryReviewDecisionOutput{Kind: "resolve", Applied: applied("refused")}, removalDropped},
		"a resolve the load's list doesn't hold yet": {FoundryReviewDecisionOutput{Kind: "resolve"}, removalDropped},
	} {
		assert.Equal(t, c.effect, removalEffect(c.decision), name)
	}
}

// Preparing a resolve that chooses an entity says how far it reaches, from the payload alone.
func TestPrepareSettleResolveNotes(t *testing.T) {
	b := &decisionsBackend{}
	session := connect(t, decisionsService(b), manager())
	settle := func(decision map[string]any) map[string]any {
		return map[string]any{"operation": "settle_review", "target": decisionsTarget, "payload": map[string]any{"review_id": "r-1", "decision": decision}}
	}
	link := settle(map[string]any{"resolve": map[string]any{"entity_key": "scus_1"}})
	prepared, refused := call(t, session, toolPrepareFoundry, link)
	require.Empty(t, refused)
	assert.Equal(t, resolveReachNote, prepared["note"])
	// Both cases, since the payload doesn't say which the review is: a name the load already
	// links another way is the next load's, and the note never claims otherwise.
	assert.Contains(t, resolveReachNote, "Where the current load still asks about the name (the review's reason is unresolved, ambiguous, collision or identifier_conflict)")
	assert.Contains(t, resolveReachNote, "at once in every document of that load that asks about it")
	assert.Contains(t, resolveReachNote, "that load keeps its link and the choice applies from the next load")
	assert.Contains(t, resolveReachNote, "{resolve: {not_in_data: true}} settles this document only")
	assert.Contains(t, resolveReachNote, "remove_review_decision")
	assert.NotContains(t, resolveReachNote, "—")
	// The note is no part of what is confirmed, and nothing was read or settled for it.
	assert.Equal(t, confirmationPayloadHash(foundryOperationPrefix+"settle_review", decisionsTarget,
		mustCanonical(SettleReviewPayload{ReviewID: "r-1", Decision: ReviewDecisionPayload{Resolve: &ReviewResolvePayload{EntityKey: "scus_1"}}})), prepared["payload_hash"])
	assert.Zero(t, b.reads, "prepare makes no call")
	assert.Zero(t, b.settles)
	assert.Empty(t, b.lists)

	// Field names match whatever their case, as they do when the payload is checked: a
	// miscased resolve settles a link, so it carries the note too.
	miscased := map[string]any{"operation": "settle_review", "target": decisionsTarget,
		"payload": map[string]any{"review_id": "r-1", "Decision": map[string]any{"Resolve": map[string]any{"Entity_Key": "scus_1"}}}}
	again, refused := call(t, session, toolPrepareFoundry, miscased)
	require.Empty(t, refused)
	assert.Equal(t, resolveReachNote, again["note"])
	assert.Equal(t, prepared["payload_hash"], again["payload_hash"], "the same change, however its keys are cased")

	// The prepared resolve still runs.
	link["confirmation_id"], link["confirmation_token"] = prepared["confirmation_id"], prepared["confirmation_token"]
	_, refused = call(t, session, toolExecuteFoundry, link)
	require.Empty(t, refused)
	assert.Equal(t, 1, b.settles)

	// Every other decision reaches its own review alone, and says nothing more.
	hash := strings.Repeat("a", 64)
	for name, decision := range map[string]map[string]any{
		"not in data": {"resolve": map[string]any{"not_in_data": true}},
		"a value":     {"prop": map[string]any{"text": "GBP"}},
		"a release":   {"release": map[string]any{"statement_hash": hash}},
		"a reject":    {"reject": map[string]any{"statement_hash": hash}},
	} {
		prepared, refused := call(t, session, toolPrepareFoundry, settle(decision))
		require.Empty(t, refused, name)
		assert.NotContains(t, prepared, "note", name)
	}
	prepared, refused = call(t, session, toolPrepareFoundry, map[string]any{"operation": "set_current_load", "target": decisionsTarget, "payload": map[string]any{"load_id": "load-1"}})
	require.Empty(t, refused)
	assert.NotContains(t, prepared, "note")

	// Read as it was sent, whatever its shape: execute's ask shows it before the payload is checked.
	for name, payload := range map[string]map[string]any{
		"nothing":                nil,
		"no decision":            {"review_id": "r-1"},
		"a decision of no shape": {"decision": "resolve"},
		"a resolve of no shape":  {"decision": map[string]any{"resolve": true}},
		"a key that is no text":  {"decision": map[string]any{"resolve": map[string]any{"entity_key": 7}}},
		"an empty key":           {"decision": map[string]any{"resolve": map[string]any{"entity_key": ""}}},
		"a review id of no text": {"review_id": 7, "decision": map[string]any{"resolve": map[string]any{"entity_key": "scus_1"}}},
	} {
		assert.Empty(t, foundryOperationNote("settle_review", payload), name)
	}
	assert.Empty(t, foundryOperationNote("create_load", map[string]any{"decision": map[string]any{"resolve": map[string]any{"entity_key": "scus_1"}}}))
}
