package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// protoSlicesEqual reports whether two lists hold equal messages, in order.
func protoSlicesEqual[M proto.Message](a, b []M) bool {
	return slices.EqualFunc(a, b, func(x, y M) bool { return proto.Equal(x, y) })
}

func listReviews(keys []string, token string) *foundryv1.ListFoundryReviewsRequest {
	return &foundryv1.ListFoundryReviewsRequest{WorkspaceId: "workspace-a", OntologyId: "o", ReviewKeys: keys, PageToken: token}
}

// Each review says what settles it, as SettleFoundryReview reads it, and
// nothing of the record is taken on trust.
func TestListFoundryReviews(t *testing.T) {
	values, _ := json.Marshal(`[{"value":"GBP","doc_id":"doc-b","quote":"billed in GBP"},{"value":12,"doc_id":"doc-c"},{"doc_id":"no-value"}]`)
	statement, _ := json.Marshal(testStatement)
	items := `{"items":[` +
		`{"$id":101,"review_key":"r-resolve","reason":"unresolved","type":"Customer","doc_id":"doc-a","norm_name":"globexx","candidates":["scus_1","scus_1","",7,"scus_2"],"quote":"Globexx","section":1,"start":4,"end":11,"confidence":0.4,"value":"x"},` +
		`{"review_key":"r-old","reason":"ambiguous","type":"Customer","doc_id":"doc-a"},` +
		`{"$id":103,"review_key":"r-prop","reason":"prop_conflict","type":"Customer","entity_key":"scus_1","prop":"currency","values":` + string(values) + `},` +
		`{"review_key":"r-held","reason":"low_confidence","doc_id":"doc-a","claim_key":"k","section":2,"start":10,"end":25,"suggested_link":"promised_to","statement":` + string(statement) + `,"confidence":7},` +
		`{"review_key":"r-held-old","reason":"unverified","doc_id":"doc-a"},` +
		`{"review_key":"r-one","reason":"conflict","doc_id":"doc-a","claim_key":"k","section":2,"start":10,"end":25,"suggested_link":"promised_to","statement":` + string(statement) + `},` +
		`{"review_key":"r-many","reason":"conflict","doc_id":"doc-a","claim_key":"k","section":2,"start":10,"end":25,"suggested_link":"partner_of","statement":` + string(statement) + `},` +
		`{"review_key":"r-before","reason":"conflict","doc_id":"doc-a"},` +
		`{"review_key":"r-other","reason":"no_link"},` +
		// A property value held back for a person keeps the value it read:
		// a scalar is listed, anything else is not.
		`{"review_key":"r-unsure","reason":"attribute_low_confidence","type":"Company","entity_key":"scom_1","prop":"founded","doc_id":"doc-d","quote":"founded in 2019","value":"2019","confidence":0.95,"claim_key":"` + testClaimKey + `","section":0,"start":3,"end":18},` +
		`{"review_key":"r-unsure-int","reason":"attribute_low_confidence","doc_id":"doc-d","quote":"12345678901234567890 seats","value":12345678901234567890},` +
		`{"review_key":"r-unsure-obj","reason":"attribute_low_confidence","doc_id":"doc-d","value":{"a":1}},` +
		`{"review_key":"r-unsure-none","reason":"attribute_low_confidence","doc_id":"doc-d","value":null},` +
		`{"reason":"unresolved","type":"Customer","doc_id":"doc-a","norm_name":"x"}],` +
		// The entities r-resolve and r-prop concern: an edge to Foundry's own
		// node, or to one with no identity, or to none, names no entity.
		`"review_concerns":[{"$from":101,"$to":201},{"$from":101,"$to":202},{"$from":101,"$to":201},{"$from":103,"$to":201},` +
		`{"$from":101,"$to":203},{"$from":101,"$to":204},{"$from":101,"$to":999}],` +
		`"concerned":[{"$id":201,"$label":"Customer","entity_key":"scus_1","name":"Globex"},{"$id":202,"$label":"Person","norm_name":"ada"},` +
		`{"$id":203,"$label":"FoundryDocument","entity_key":"d"},{"$id":204,"$label":"Customer"}]}`
	s, _, queries := reviewService(t, items)
	out, err := s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	if out.GetLoadId() != "load-1" || out.GetNextPageToken() != "" || len(out.GetReviews()) != 14 {
		t.Fatalf("%+v", out)
	}
	settle := map[string]foundryv1.FoundryReviewSettle{}
	for _, r := range out.GetReviews() {
		settle[r.GetReviewKey()] = r.GetSettle()
	}
	want := map[string]foundryv1.FoundryReviewSettle{
		"r-resolve": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RESOLVE, "r-old": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_STALE,
		"r-prop": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_PROP, "r-held": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE,
		"r-held-old": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_STALE, "r-one": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE,
		"r-many": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_UNSPECIFIED, "r-before": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_UNSPECIFIED,
		"r-other": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_UNSPECIFIED, "": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_STALE,
		// A held value is settled as a value is, where its review names whose
		// value it is and says what was read.
		"r-unsure": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_PROP, "r-unsure-int": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_STALE,
		"r-unsure-obj": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_STALE, "r-unsure-none": foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_STALE,
	}
	for key, w := range want {
		if settle[key] != w {
			t.Errorf("%s settles by %v, not %v", key, settle[key], w)
		}
	}
	resolve := out.GetReviews()[0]
	if strings.Join(resolve.GetCandidates(), ",") != "scus_1,scus_2" || resolve.GetQuote() != "Globexx" || resolve.GetConfidence() != 0.4 ||
		resolve.GetSpan().GetSection() != 1 || resolve.GetSpan().GetStart() != 4 || resolve.GetSpan().GetEnd() != 11 {
		t.Fatalf("resolve %+v", resolve)
	}
	globex := &foundryv1.FoundryReviewEntity{Type: "Customer", EntityKey: "scus_1", Name: "Globex"}
	if want := []*foundryv1.FoundryReviewEntity{globex, {Type: "Person", NormName: "ada"}}; !protoSlicesEqual(resolve.GetEntities(), want) {
		t.Fatalf("resolve concerns %v, not %v", resolve.GetEntities(), want)
	}
	if !protoSlicesEqual(out.GetReviews()[2].GetEntities(), []*foundryv1.FoundryReviewEntity{globex}) || len(out.GetReviews()[1].GetEntities()) != 0 {
		t.Fatalf("each review names its own: %v, %v", out.GetReviews()[2].GetEntities(), out.GetReviews()[1].GetEntities())
	}
	prop := out.GetReviews()[2]
	if len(prop.GetValues()) != 2 || prop.GetValues()[0].GetValueJson() != `"GBP"` || prop.GetValues()[0].GetQuote() != "billed in GBP" ||
		prop.GetValues()[1].GetValueJson() != "12" || prop.GetSpan() != nil {
		t.Fatalf("prop values %+v", prop.GetValues())
	}
	held := out.GetReviews()[3]
	if held.GetStatementHash() != testRead || held.GetStatementJson() != testStatement || held.Confidence != nil {
		t.Fatalf("held %+v", held)
	}
	// A value held back is its review's one value, with the document and the
	// words it was read from; every digit of a number is kept. A value that
	// is no scalar, or none, lists nothing, and no other reason reads it.
	unsure := out.GetReviews()[9]
	if want := (foundrymodel.FoundryHeldValue{Type: "Company", EntityKey: "scom_1", Prop: "founded", ClaimKey: testClaimKey}).Hash(); unsure.GetStatementHash() != want {
		t.Fatalf("a held value's hash %q, want %q", unsure.GetStatementHash(), want)
	}
	if want := []*foundryv1.FoundryReviewValue{{ValueJson: `"2019"`, DocId: "doc-d", Quote: "founded in 2019"}}; unsure.GetReviewKey() != "r-unsure" ||
		!protoSlicesEqual(unsure.GetValues(), want) || unsure.GetConfidence() != 0.95 || unsure.GetProp() != "founded" || unsure.GetEntityKey() != "scom_1" {
		t.Fatalf("a held-back value %+v", unsure)
	}
	if digits := out.GetReviews()[10].GetValues(); len(digits) != 1 || digits[0].GetValueJson() != "12345678901234567890" {
		t.Fatalf("a held-back number %+v", digits)
	}
	if len(out.GetReviews()[11].GetValues()) != 0 || len(out.GetReviews()[12].GetValues()) != 0 || len(resolve.GetValues()) != 0 {
		t.Fatalf("values of no scalar: %v, %v; of another reason: %v", out.GetReviews()[11].GetValues(), out.GetReviews()[12].GetValues(), resolve.GetValues())
	}
	// The page, then what is stated at its held claims' places: r-held and
	// r-one state one thing at theirs, so either can be approved.
	if len(*queries) != 2 || !strings.Contains((*queries)[1], placesRead) {
		t.Fatalf("read %d times: %v", len(*queries), *queries)
	}
	for _, r := range out.GetReviews() {
		if r.GetNotApprovable() != "" || r.GetRow() != nil {
			t.Fatalf("%s: not approvable %q, row %v", r.GetReviewKey(), r.GetNotApprovable(), r.GetRow())
		}
	}
	q := (*queries)[0]
	for _, part := range []string{`"foundry_load"`, `"load-1"`, `"FoundryReview"`, `"start":{"literal":0}`, `"end":{"literal":51}`, `"chunk_key","kind","row_key","row_source","item","value"]`,
		`"out_e":{"input":{"nodes":{"reference":{"var":"review_nodes"}}},"label":"FOUNDRY_CONCERNS"}`, `"returns":["items","review_concerns","concerned"]`} {
		if !strings.Contains(q, part) {
			t.Fatalf("read %s lacks %s", q, part)
		}
	}
}

// A full page says where the next starts, up to the 10,000th review.
func TestListFoundryReviewsPages(t *testing.T) {
	var many []string
	for i := range 51 {
		many = append(many, fmt.Sprintf(`{"review_key":"r-%d","reason":"no_link"}`, i))
	}
	s, _, _ := reviewService(t, `{"items":[`+strings.Join(many, ",")+`]}`)
	out, err := s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.GetReviews()) != 50 || out.GetNextPageToken() != "load-1:50" {
		t.Fatalf("%d reviews, next %q", len(out.GetReviews()), out.GetNextPageToken())
	}
	s, _, queries := reviewService(t, `{"items":[`+strings.Join(many, ",")+`]}`)
	out, err = s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews(nil, "load-1:9950"))
	if err != nil {
		t.Fatal(err)
	}
	if out.GetNextPageToken() != "load-1:10000" || !strings.Contains((*queries)[0], `"start":{"literal":9950}`) {
		t.Fatalf("next %q after %s", out.GetNextPageToken(), (*queries)[0])
	}
	s, _, _ = reviewService(t, `{"items":[`+strings.Join(many, ",")+`]}`)
	out, err = s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews(nil, "load-1:10000"))
	if err != nil || out.GetNextPageToken() != "" {
		t.Fatalf("past the last page: %v %q", err, out.GetNextPageToken())
	}
	// A page of a load no longer current is never read from another's.
	s, db, queries := reviewService(t, `{"items":[`+strings.Join(many, ",")+`]}`)
	newer := "load-2"
	db.ontology.CurrentLoadID, db.load.ID = &newer, newer
	_, err = s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews(nil, "load-1:50"))
	if status.Code(err) != codes.FailedPrecondition || len(*queries) != 0 {
		t.Fatalf("another load's page: %v after %d reads", err, len(*queries))
	}
}

// Named reviews are read by key alone.
func TestListFoundryReviewsByKey(t *testing.T) {
	s, _, queries := reviewService(t, `{"items":[{"review_key":"r-2","reason":"no_link"}]}`)
	out, err := s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews([]string{"r-1", "r-2"}, ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.GetReviews()) != 1 || out.GetNextPageToken() != "" {
		t.Fatalf("%+v", out)
	}
	q := (*queries)[0]
	for _, part := range []string{`"or"`, `"r-1"`, `"r-2"`, `"end":{"literal":2}`} {
		if !strings.Contains(q, part) {
			t.Fatalf("read %s lacks %s", q, part)
		}
	}
}

func TestListFoundryReviewsRefusals(t *testing.T) {
	ctx := ports.WithActor(context.Background(), reviewer)
	tooMany := make([]string, 51)
	for i := range tooMany {
		tooMany[i] = fmt.Sprint("r-", i)
	}
	for name, req := range map[string]*foundryv1.ListFoundryReviewsRequest{
		"too many keys":    listReviews(tooMany, ""),
		"keys and a token": listReviews([]string{"r-1"}, "50"),
		"an empty key":     listReviews([]string{""}, ""),
		"a control key":    listReviews([]string{"r\n1"}, ""),
		"a long key":       listReviews([]string{strings.Repeat("r", 257)}, ""),
		"a word token":     listReviews(nil, "load-1:next"),
		"a zero token":     listReviews(nil, "load-1:0"),
		"a padded token":   listReviews(nil, "load-1:050"),
		"a deep token":     listReviews(nil, "load-1:10001"),
		"no load":          listReviews(nil, ":50"),
		"an offset alone":  listReviews(nil, "50"),
	} {
		s, _, queries := reviewService(t, `{"items":[]}`)
		if _, err := s.ListFoundryReviews(ctx, req); status.Code(err) != codes.InvalidArgument || len(*queries) != 0 {
			t.Errorf("%s: %v after %d reads", name, err, len(*queries))
		}
	}

	s, db, _ := reviewService(t, `{"items":[]}`)
	db.ontology.CurrentLoadID = nil
	if _, err := s.ListFoundryReviews(ctx, listReviews(nil, "")); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("no load: %v", err)
	}
	s, db, _ = reviewService(t, `{"items":[]}`)
	db.load.Status = foundrymodel.FoundryLoadWriting
	if _, err := s.ListFoundryReviews(ctx, listReviews(nil, "")); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("a load writing: %v", err)
	}
	s, _, _ = reviewService(t, `{"items":[]}`)
	s.deps.Graph = graphFunc(func(context.Context, string, []byte) (int, []byte, error) { return 503, []byte(`{}`), nil })
	if _, err := s.ListFoundryReviews(ctx, listReviews(nil, "")); status.Code(err) != codes.Unavailable {
		t.Fatalf("a database that refused: %v", err)
	}
	s, _, _ = reviewService(t, `not json`)
	if _, err := s.ListFoundryReviews(ctx, listReviews(nil, "")); status.Code(err) != codes.Internal {
		t.Fatalf("an answer that isn't JSON: %v", err)
	}
	s, _, _ = reviewService(t, `{"items":[]}`)
	s.deps.Graph = nil
	if _, err := s.ListFoundryReviews(ctx, listReviews(nil, "")); status.Code(err) != codes.Unavailable {
		t.Fatalf("no graph: %v", err)
	}
	s, _, _ = reviewService(t, `{"items":[]}`)
	if _, err := s.ListFoundryReviews(ctx, &foundryv1.ListFoundryReviewsRequest{WorkspaceId: "workspace-a", OntologyId: "other"}); status.Code(err) != codes.NotFound {
		t.Fatalf("another ontology: %v", err)
	}
}

// load_id reads a staged load's reviews, ready or partial, from that load;
// another load that isn't current, or a staged one still written, is
// refused before anything is read.
func TestListFoundryReviewsOfAStagedLoad(t *testing.T) {
	ctx := ports.WithActor(context.Background(), reviewer)
	staged := func(req *foundryv1.ListFoundryReviewsRequest) *foundryv1.ListFoundryReviewsRequest {
		req.LoadId = "load-s"
		return req
	}
	s, db, queries := reviewService(t, `{"items":[{"review_key":"r-1","reason":"no_link"}]}`)
	db.load = &foundrymodel.FoundryLoad{ID: "load-s", VersionID: "v", Status: foundrymodel.FoundryLoadPartial, Origin: foundrymodel.FoundryLoadStaged}
	out, err := s.ListFoundryReviews(ctx, staged(listReviews(nil, "")))
	if err != nil || out.GetLoadId() != "load-s" || len(out.GetReviews()) != 1 {
		t.Fatalf("a staged load's reviews: %v %+v", err, out)
	}
	if !strings.Contains((*queries)[0], `"load-s"`) {
		t.Fatalf("read another load: %s", (*queries)[0])
	}
	if _, err := s.ListFoundryReviews(ctx, staged(listReviews(nil, "load-1:50"))); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("another load's page: %v", err)
	}
	for what, change := range map[string]func(){
		"still written":           func() { db.load.Status = foundrymodel.FoundryLoadWriting },
		"neither current, staged": func() { db.load.Origin = foundrymodel.FoundryLoadByRefresh },
	} {
		s, db, queries = reviewService(t, `{"items":[]}`)
		db.load = &foundrymodel.FoundryLoad{ID: "load-s", VersionID: "v", Status: foundrymodel.FoundryLoadReady, Origin: foundrymodel.FoundryLoadStaged}
		change()
		if _, err := s.ListFoundryReviews(ctx, staged(listReviews(nil, ""))); status.Code(err) != codes.FailedPrecondition || len(*queries) != 0 {
			t.Errorf("%s: %v after %d reads", what, err, len(*queries))
		}
	}
}

// rowReview is a table row's review as the engine stores it: its chunk, its
// row's kind, key and source, and its record as JSON text (item).
func rowReview(key, kind, source, rowKey, item string) string {
	fields := map[string]any{"review_key": key, "chunk_key": "chunk-1", "kind": kind, "row_key": rowKey, "row_source": source, "row_hash": "h", "ordinal": 0}
	if item != "" {
		fields["item"] = item
	}
	raw, _ := json.Marshal(fields)
	return string(raw)
}

// A table row's review says what its row stated and why the load didn't
// write it, read from the engine's record without trust: no decision
// settles one, and nothing a decision reads is set.
func TestListFoundryReviewsRows(t *testing.T) {
	const (
		orders   = "resolve\x1fsrc_orders\x1forders\x1f"
		plane    = `{"type":"Plane","key":"sN123AB"}`
		helio    = `{"type":"Company","norm_name":"helio"}`
		row      = `"row":{"key":"7","hash":"h"}`
		fact     = `"fact":{"link":"operated_by","subject_key":` + plane + `,"object_key":` + helio + `,"props":[],` + row + `}`
		profiles = "resolve\x1ffoundry_enrichment\x1fenrichment_people\x1f"
	)
	long, _ := json.Marshal(strings.Repeat("v", maxRowValueBytes))
	items := []string{
		rowReview("dangling", "fact", orders+"7", "7", `{"kind":"fact",`+fact+`,"reason":{"dangling":{"entity":`+helio+`}}}`),
		rowReview("held", "fact", orders+"8", "8", `{"kind":"fact",`+fact+`,"reason":{"review":"conflict"}}`),
		rowReview("violation", "fact", orders+"9", "9", `{"kind":"fact",`+fact+`,"reason":{"review":{"violation":{"constraint":"one_operator","entities":[]}}}}`),
		rowReview("prop", "prop", orders+"10", "10", `{"kind":"prop","entity":`+plane+`,"prop":"seats","value":180,`+row+`}`),
		rowReview("entity", "entity", orders+"11", "11", `{"kind":"entity","key":`+plane+`,"props":[["seats",180]],`+row+`,"role":"enrich"}`),
		// A row key may hold U+001F: it is the row's own property.
		rowReview("split", "prop", orders+"a\x1fb", "a\x1fb", `{"kind":"prop","entity":`+helio+`,"prop":"name","value":"Helio",`+row+`}`),
		// People enrichment's row key is the provider's profile id: neither
		// it nor the value the profile gave is listed.
		rowReview("profile", "prop", profiles+"prof_1", "prof_1", `{"kind":"prop","entity":`+plane+`,"prop":"title","value":"CTO",`+row+`}`),
		rowReview("long", "prop", orders+"12", "12", `{"kind":"prop","entity":`+plane+`,"prop":"notes","value":`+string(long)+`,`+row+`}`),
		// Records that can't be read: too long, not JSON, a kind or a reason
		// no one knows, an entity of neither identity or of both, no record.
		rowReview("big", "fact", orders+"13", "13", `{"kind":"fact",`+fact+`,"reason":{"review":"conflict"},"pad":"`+strings.Repeat("x", maxRowItemBytes)+`"}`),
		rowReview("broken", "entity", orders+"14", "14", `{"kind":"entity"`),
		rowReview("other-kind", "note", "nowhere", "15", `{"kind":"note"}`),
		rowReview("other-reason", "fact", orders+"16", "16", `{"kind":"fact",`+fact+`,"reason":{"review":"Not A Reason"}}`),
		rowReview("no-entity", "entity", orders+"17", "17", `{"kind":"entity","key":{"type":"Plane","key":"k","norm_name":"n"},`+row+`}`),
		rowReview("no-item", "prop", orders+"18", "18", ""),
		// A record that also holds what a document's review does is a row's.
		`{"review_key":"both","chunk_key":"chunk-1","reason":"unresolved","type":"Customer","doc_id":"doc-a","norm_name":"x","quote":"q","claim_key":"k"}`,
	}
	s, _, queries := reviewService(t, `{"items":[`+strings.Join(items, ",")+`]}`)
	out, err := s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	// No held statement is listed: nothing is read of any place.
	if len(out.GetReviews()) != len(items) || len(*queries) != 1 {
		t.Fatalf("%d reviews after %d reads", len(out.GetReviews()), len(*queries))
	}
	planeEntity := &foundryv1.FoundryReviewEntity{Type: "Plane", EntityKey: "sN123AB"}
	helioEntity := &foundryv1.FoundryReviewEntity{Type: "Company", NormName: "helio"}
	ordersRow := func(kind, key string) *foundryv1.FoundryReviewRow {
		return &foundryv1.FoundryReviewRow{Kind: kind, SourceId: "src_orders", Mapping: "orders", RowKey: key}
	}
	factRow := func(key string, waits *foundryv1.FoundryReviewEntity) *foundryv1.FoundryReviewRow {
		r := ordersRow("fact", key)
		r.Link, r.Subject, r.Object, r.WaitsFor = "operated_by", planeEntity, helioEntity, waits
		return r
	}
	propRow := func(key, prop, value string, waits *foundryv1.FoundryReviewEntity) *foundryv1.FoundryReviewRow {
		r := ordersRow("prop", key)
		r.Prop, r.ValueJson, r.WaitsFor = prop, value, waits
		return r
	}
	missing := ordersRow("entity", "11")
	missing.WaitsFor = planeEntity
	profile := &foundryv1.FoundryReviewRow{Kind: "prop", SourceId: "foundry_enrichment", Mapping: "enrichment_people", Prop: "title", WaitsFor: planeEntity}
	want := []*foundryv1.FoundryReview{
		{ReviewKey: "dangling", Reason: "row_dangling", Row: factRow("7", helioEntity)},
		{ReviewKey: "held", Reason: "row_conflict", Row: factRow("8", planeEntity)},
		{ReviewKey: "violation", Reason: "row_violation", Row: factRow("9", planeEntity)},
		{ReviewKey: "prop", Reason: "row_prop_conflict", Row: propRow("10", "seats", "180", planeEntity)},
		{ReviewKey: "entity", Reason: "row_missing_entity", Row: missing},
		{ReviewKey: "split", Reason: "row_prop_conflict", Row: propRow("a\x1fb", "name", `"Helio"`, helioEntity)},
		{ReviewKey: "profile", Reason: "row_prop_conflict", Row: profile},
		{ReviewKey: "long", Reason: "row_prop_conflict", Row: propRow("12", "notes", "", planeEntity)},
		{ReviewKey: "big", Reason: "row_unreadable", Row: ordersRow("fact", "13")},
		{ReviewKey: "broken", Reason: "row_unreadable", Row: ordersRow("entity", "14")},
		{ReviewKey: "other-kind", Reason: "row_unreadable", Row: &foundryv1.FoundryReviewRow{RowKey: "15"}},
		{ReviewKey: "other-reason", Reason: "row_unreadable", Row: factRow("16", planeEntity)},
		{ReviewKey: "no-entity", Reason: "row_missing_entity", Row: ordersRow("entity", "17")},
		{ReviewKey: "no-item", Reason: "row_unreadable", Row: ordersRow("prop", "18")},
		{ReviewKey: "both", Reason: "row_unreadable", Row: &foundryv1.FoundryReviewRow{}},
	}
	for i, r := range out.GetReviews() {
		if !proto.Equal(r, want[i]) {
			t.Errorf("%s:\n got %v\nwant %v", want[i].GetReviewKey(), r, want[i])
		}
		if r.GetSettle() != foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_UNSPECIFIED {
			t.Errorf("%s settles by %v", r.GetReviewKey(), r.GetSettle())
		}
	}
}

// A page of row reviews may hold more than one read answers, since each
// keeps all its row stated: the page is read again without the records, and
// lists as it did before rows were read, each row's review unreadable. A
// read the host refuses for another reason is not made twice.
func TestListFoundryReviewsRowsTooLarge(t *testing.T) {
	ctx := ports.WithActor(context.Background(), reviewer)
	page := `{"items":[` + rowReview("r-1", "fact", "resolve\x1fsrc_orders\x1forders\x1f7", "7", "") + `,{"review_key":"r-2","reason":"no_link"}]}`
	for name, first := range map[string]func() (int, []byte, error){
		"past the response limit": func() (int, []byte, error) {
			return 0, nil, status.Error(codes.ResourceExhausted, "query response exceeds broker limit")
		},
		"refused by the database": func() (int, []byte, error) { return 413, []byte(`{}`), nil },
	} {
		s, _, _ := reviewService(t, `{"items":[]}`)
		var queries []string
		s.deps.Graph = graphFunc(func(_ context.Context, _ string, query []byte) (int, []byte, error) {
			queries = append(queries, string(query))
			if strings.Contains(string(query), `"item"`) {
				return first()
			}
			return 200, []byte(page), nil
		})
		out, err := s.ListFoundryReviews(ctx, listReviews(nil, ""))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(queries) != 2 || !strings.Contains(queries[1], `"chunk_key","kind","row_key","row_source","value"]`) || len(out.GetReviews()) != 2 {
			t.Fatalf("%s: %d reviews after %v", name, len(out.GetReviews()), queries)
		}
		want := &foundryv1.FoundryReview{ReviewKey: "r-1", Reason: "row_unreadable",
			Row: &foundryv1.FoundryReviewRow{Kind: "fact", SourceId: "src_orders", Mapping: "orders", RowKey: "7"}}
		if !proto.Equal(out.GetReviews()[0], want) || out.GetReviews()[1].GetReason() != "no_link" {
			t.Fatalf("%s: %v", name, out.GetReviews())
		}
	}
	s, _, _ := reviewService(t, `{"items":[]}`)
	reads := 0
	s.deps.Graph = graphFunc(func(context.Context, string, []byte) (int, []byte, error) {
		reads++
		return 0, nil, status.Error(codes.FailedPrecondition, "tenant queries are disabled")
	})
	if _, err := s.ListFoundryReviews(ctx, listReviews(nil, "")); status.Code(err) != codes.FailedPrecondition || reads != 1 {
		t.Fatalf("a paused database: %v after %d reads", err, reads)
	}
	// Nor is one a database answers busy: read again without the records, a
	// page that then read would list every row's review unreadable.
	reads = 0
	s.deps.Graph = graphFunc(func(context.Context, string, []byte) (int, []byte, error) {
		reads++
		if reads == 1 {
			return 503, []byte(`{}`), nil
		}
		return 200, []byte(page), nil
	})
	if _, err := s.ListFoundryReviews(ctx, listReviews(nil, "")); status.Code(err) != codes.Unavailable || reads != 1 {
		t.Fatalf("a busy database: %v after %d reads", err, reads)
	}
}

// What is stated at held claims' places only says ahead of time what settle
// refuses: a read of it that fails leaves the page listed, as it was before
// the list read it.
func TestListFoundryReviewsTwoReadingsUnread(t *testing.T) {
	statement, _ := json.Marshal(testStatement)
	page := fmt.Sprintf(`{"items":[{"review_key":"r-one","reason":"low_confidence","doc_id":"doc-a","claim_key":"k1","section":2,"start":10,"end":25,"suggested_link":"promised_to","statement":%s}]}`, statement)
	s, _, _ := reviewService(t, `{"items":[]}`)
	reads := 0
	s.deps.Graph = graphFunc(func(context.Context, string, []byte) (int, []byte, error) {
		reads++
		if reads == 1 {
			return 200, []byte(page), nil
		}
		return 503, []byte(`{}`), nil
	})
	out, err := s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews(nil, ""))
	if err != nil || reads != 2 {
		t.Fatalf("%v after %d reads", err, reads)
	}
	if len(out.GetReviews()) != 1 || out.GetReviews()[0].GetNotApprovable() != "" ||
		out.GetReviews()[0].GetSettle() != foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE {
		t.Fatalf("listed %v", out.GetReviews())
	}
}

// A held statement whose claim and place another statement shares can't be
// approved: a release names the place, not the statement. The list says so,
// from one read of the page's claim keys, and still offers the reject.
func TestListFoundryReviewsTwoReadings(t *testing.T) {
	statement, _ := json.Marshal(testStatement)
	other, _ := json.Marshal(strings.Replace(testStatement, `"props":{}`, `"props":{"term":"24"}`, 1))
	held := func(key, claim string, start int, statement []byte) string {
		return fmt.Sprintf(`{"review_key":%q,"reason":"low_confidence","doc_id":"doc-a","claim_key":%q,"section":2,"start":%d,"end":%d,"suggested_link":"promised_to","statement":%s}`,
			key, claim, start, start+15, statement)
	}
	items := `{"items":[` + strings.Join([]string{
		held("r-one", "k1", 10, statement), held("r-other", "k1", 10, other),
		// The same claim elsewhere, the same statement twice at a place, and
		// another claim at the first place: each states one thing there.
		held("r-moved", "k1", 40, statement), held("r-same-a", "k2", 10, statement), held("r-same-b", "k2", 10, statement),
		held("r-alone", "k3", 10, other),
		`{"review_key":"r-name","reason":"unresolved","type":"Customer","doc_id":"doc-a","norm_name":"x"}`,
	}, ",") + `]}`
	s, _, queries := reviewService(t, items)
	out, err := s.ListFoundryReviews(ports.WithActor(context.Background(), reviewer), listReviews(nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.GetReviews()) != 7 {
		t.Fatalf("%d reviews", len(out.GetReviews()))
	}
	for _, r := range out.GetReviews() {
		want := ""
		if r.GetReviewKey() == "r-one" || r.GetReviewKey() == "r-other" {
			want = "two_readings"
		}
		if r.GetNotApprovable() != want {
			t.Errorf("%s: not approvable %q, not %q", r.GetReviewKey(), r.GetNotApprovable(), want)
		}
		if held := r.GetReviewKey() != "r-name"; held && r.GetSettle() != foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE {
			t.Errorf("%s settles by %v: a reject is still taken", r.GetReviewKey(), r.GetSettle())
		}
	}
	if len(*queries) != 2 {
		t.Fatalf("read %d times", len(*queries))
	}
	// One read, of the load's reviews by claim key (each key once), which
	// names its document: no other predicate.
	q := (*queries)[1]
	eq := func(property, value string) string {
		return `{"eq":{"left":{"property":"` + property + `"},"right":{"constant":{"string":"` + value + `"}}}}`
	}
	want := `{"and":{"predicates":[` + eq("foundry_load", "load-1") + `,` + eq("$label", "FoundryReview") + `,{"or":{"predicates":[` +
		eq("claim_key", "k1") + `,` + eq("claim_key", "k2") + `,` + eq("claim_key", "k3") + `]}}]}}`
	for _, part := range []string{want, `"count":{"literal":1001}`, placesRead, `"request_type":"read"`} {
		if !strings.Contains(q, part) {
			t.Fatalf("read %s lacks %s", q, part)
		}
	}
}

// One read of claim keys returns at most 1,000 reviews: past them, only the
// places already seen to hold two statements are told, and the engine's
// refusal stands for the rest.
func TestTwoReadingsPastTheLimit(t *testing.T) {
	row := func(start int, statement string) string {
		return fmt.Sprintf(`{"doc_id":"doc-a","claim_key":"k","section":0,"start":%d,"end":%d,"statement":%q}`, start, start+1, statement)
	}
	rows := []string{row(0, "a"), row(0, "b"), `{"doc_id":"doc-a","claim_key":"k","section":0,"start":1,"end":2}`, row(1, "a")}
	for i := len(rows); i < maxPlaceReviews; i++ {
		rows = append(rows, row(2, "a"))
	}
	rows = append(rows, row(2, "b"), row(2, "c"))
	s, _, queries := reviewService(t, `{"items":[`+strings.Join(rows, ",")+`]}`)
	ctx := ports.WithActor(context.Background(), reviewer)
	o := &foundrymodel.FoundryOntology{ID: "o", TenantID: "tenant-a"}
	at := func(start int64) claimPlace { return claimPlace{doc: "doc-a", key: "k", start: start, end: start + 1} }
	double, err := s.twoReadings(ctx, o, "load-1", []claimPlace{at(0), at(1), at(2)})
	if err != nil {
		t.Fatal(err)
	}
	// A review with no statement states "" there, as the cards index reads it.
	if !double[at(0)] || !double[at(1)] || double[at(2)] || len(*queries) != 1 {
		t.Fatalf("%v after %d reads", double, len(*queries))
	}
	if double, err := s.twoReadings(ctx, o, "load-1", nil); err != nil || len(double) != 0 || len(*queries) != 1 {
		t.Fatalf("no places: %v %v after %d reads", double, err, len(*queries))
	}
}

// A property's value is one JSON string, number or boolean.
func TestScalarJSON(t *testing.T) {
	for raw, want := range map[string]bool{
		`"2019"`: true, `""`: true, `12`: true, `-1.5e3`: true, `true`: true, `false`: true, ` "x" `: true,
		``: false, `null`: false, `{"a":1}`: false, `[1]`: false, `"x" "y"`: false, `1 2`: false, `nope`: false, `"open`: false,
	} {
		if got := scalarJSON(json.RawMessage(raw)); got != want {
			t.Errorf("%q: %v, not %v", raw, got, want)
		}
	}
}
