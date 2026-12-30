package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// reviewPage is how many reviews one page lists.
	reviewPage = 50
	// maxReviewKeys is how many reviews one call names.
	maxReviewKeys = 50
	// maxReviewOffset is how deep pages go, as the site's Records do.
	maxReviewOffset = 10_000
	// maxReviewKeyBytes is the longest review key settle takes.
	maxReviewKeyBytes = 256
	// maxRowItemBytes is the longest record of a table row's review (its
	// item) that is read: a longer one lists as row_unreadable.
	maxRowItemBytes = 64 << 10
	// maxRowValueBytes is the longest value of a row's property that is
	// listed: 50 reviews a page, each with what its row gave.
	maxRowValueBytes = 2 << 10
	// maxPlaceReviews is how many reviews one read of claim keys returns
	// (twoReadings).
	maxPlaceReviews = 1000
	// notApprovableTwoReadings is FoundryReview.not_approvable for a held
	// statement whose claim and place another statement shares.
	notApprovableTwoReadings = "two_readings"
)

// reviewProperties are what a review's record says, as SettleFoundryReview
// reads it, what a table row's review (chunk_key) keeps of its row, and the
// value a held-back property value's review (attribute_low_confidence) read.
var reviewProperties = []string{"review_key", "reason", "type", "doc_id", "quote", "section", "start", "end", "norm_name", "candidates",
	"entity_key", "prop", "values", "suggested_link", "statement", "claim_key", "confidence",
	"chunk_key", "kind", "row_key", "row_source", "item",
	"value",
}

// placeProperties are what twoReadings reads of each review of a claim key.
var placeProperties = []string{"doc_id", "claim_key", "section", "start", "end", "statement"}

// resolveReasons are the reasons a resolve decision settles, heldReasons a
// release or a reject, as SettleFoundryReview takes them.
var (
	resolveReasons = map[string]bool{"unresolved": true, "ambiguous": true, "collision": true, "identifier_conflict": true, "adjudicated": true,
		"legal_form": true, "part_name": true, "own_name": true}
	heldReasons = map[string]bool{"low_confidence": true, "unverified": true, "conflict": true}
)

// ListFoundryReviews lists the reviews the ontology's current load holds,
// or a staged load's (load_id, reviewLoad), read from its database as the
// caller, each with what settles it as
// SettleFoundryReview would and the entities it concerns: a page at a time
// (an offset into one load, at most 10,000 deep), or the reviews review_keys
// names. A review a decision settled stays listed until a load writes the
// decision; ListFoundryReviewDecisions lists those. A table row's review is
// listed too, with what its row stated and no decision (rowReviewToProto),
// and a held statement no release is taken of says why (not_approvable,
// twoReadings: one more read of a page that holds a held statement).
func (s *Service) ListFoundryReviews(ctx context.Context, req *foundryv1.ListFoundryReviewsRequest) (*foundryv1.ListFoundryReviewsResponse, error) {
	o, err := s.liveFoundryOntology(ctx, req.GetWorkspaceId(), req.GetOntologyId())
	if err != nil {
		return nil, err
	}
	keys := req.GetReviewKeys()
	// A page token is the load its list read and where the next page
	// starts: <load id>:<offset>.
	tokenLoad, offset := "", 0
	switch token := req.GetPageToken(); {
	case len(keys) > maxReviewKeys:
		return nil, status.Errorf(codes.InvalidArgument, "review_keys names at most %d reviews", maxReviewKeys)
	case len(keys) > 0 && token != "":
		return nil, status.Error(codes.InvalidArgument, "review_keys and page_token can't be used together")
	case token != "":
		var at string
		tokenLoad, at, _ = strings.Cut(token, ":")
		offset, err = strconv.Atoi(at)
		if err != nil || tokenLoad == "" || offset <= 0 || offset > maxReviewOffset || strconv.Itoa(offset) != at {
			return nil, status.Error(codes.InvalidArgument, "page_token is not one this list returned")
		}
	}
	for _, key := range keys {
		if key == "" || len(key) > maxReviewKeyBytes || strings.ContainsFunc(key, unicode.IsControl) {
			return nil, status.Error(codes.InvalidArgument, "each review key is 1 to 256 bytes")
		}
	}
	load, err := s.reviewLoad(ctx, o, req.GetLoadId())
	switch {
	case err != nil:
		return nil, err
	case tokenLoad != "" && tokenLoad != load.ID:
		return nil, status.Error(codes.FailedPrecondition, "another load became current since the first page: list the reviews again")
	case s.deps.Graph == nil:
		return nil, status.Error(codes.Unavailable, "graph reads are not available here")
	}
	predicates := []any{eqConstant("foundry_load", load.ID), eqConstant("$label", "FoundryReview")}
	if len(keys) > 0 {
		either := make([]any, 0, len(keys))
		for _, key := range keys {
			either = append(either, eqConstant("review_key", key))
		}
		predicates = append(predicates, map[string]any{"or": map[string]any{"predicates": either}})
	}
	// One past the page says whether another follows.
	end := offset + reviewPage + 1
	if len(keys) > 0 {
		end = len(keys)
	}
	reviews := map[string]any{"nodes": map[string]any{"reference": map[string]string{"var": "review_nodes"}}}
	concerns := func(step string) map[string]any {
		return map[string]any{step: map[string]any{"input": reviews, "label": "FOUNDRY_CONCERNS"}}
	}
	read := func(properties []string) (int, []byte, error) {
		entries := []any{
			map[string]any{"query": map[string]any{"name": "review_nodes", "root": map[string]any{"range": map[string]any{
				"input": map[string]any{"nodes_where": map[string]any{"predicate": map[string]any{"and": map[string]any{"predicates": predicates}}}},
				"start": map[string]int{"literal": offset}, "end": map[string]int{"literal": end},
			}}}},
			map[string]any{"query": map[string]any{"name": "items", "root": map[string]any{"value_map": map[string]any{"input": reviews,
				"properties": append([]string{"$id"}, properties...)}}}},
			// The entities each concerns: the edges say whose, the nodes who.
			map[string]any{"query": map[string]any{"name": "review_concerns", "root": map[string]any{"edge_properties": map[string]any{"input": concerns("out_e")}}}},
			map[string]any{"query": map[string]any{"name": "concerned", "root": map[string]any{"values": map[string]any{
				"input":      map[string]any{"dedup": map[string]any{"input": concerns("out")}},
				"properties": []string{"$id", "$label", "entity_key", "norm_name", "name"},
			}}}},
		}
		body, err := json.Marshal(map[string]any{"request_type": "read", "query": map[string]any{"read": map[string]any{
			"entries": entries, "returns": []string{"items", "review_concerns", "concerned"}}}})
		if err != nil {
			return 0, nil, status.Errorf(codes.Internal, "build the read: %v", err)
		}
		return s.deps.Graph.ReadQuery(ctx, o.TenantID, body)
	}
	code, out, err := read(reviewProperties)
	// A row's review keeps everything its row stated (item), so a page of
	// them may be more than a read answers: the page is read again without
	// it, as it listed before rows were read, each row review unreadable.
	// Only a read too large asks for that (the broker's ResourceExhausted,
	// hosted's and an install's alike, or the database's 413): any other
	// answer, a busy or starting database's, is the page's, read once.
	if status.Code(err) == codes.ResourceExhausted || err == nil && code == http.StatusRequestEntityTooLarge {
		code, out, err = read(slices.DeleteFunc(slices.Clone(reviewProperties), func(p string) bool { return p == "item" }))
	}
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, status.Error(codes.Unavailable, "the review graph could not be read; try again")
	}
	var response struct {
		Items    []map[string]json.RawMessage `json:"items"`
		Concerns []struct {
			From int64 `json:"$from"`
			To   int64 `json:"$to"`
		} `json:"review_concerns"`
		Concerned []struct {
			ID        int64  `json:"$id"`
			Label     string `json:"$label"`
			EntityKey string `json:"entity_key"`
			NormName  string `json:"norm_name"`
			Name      string `json:"name"`
		} `json:"concerned"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return nil, status.Error(codes.Internal, "read review graph response")
	}
	result := &foundryv1.ListFoundryReviewsResponse{LoadId: load.ID}
	if len(keys) == 0 && len(response.Items) > reviewPage {
		response.Items = response.Items[:reviewPage]
		if next := offset + reviewPage; next <= maxReviewOffset {
			result.NextPageToken = load.ID + ":" + strconv.Itoa(next)
		}
	}
	// An entity is one of the ontology's, by the identity a review names it
	// by: Foundry's own nodes, and one with neither, are left out.
	entities := map[int64]*foundryv1.FoundryReviewEntity{}
	for _, e := range response.Concerned {
		if e.Label != "" && !strings.HasPrefix(e.Label, "Foundry") && (e.EntityKey != "") != (e.NormName != "") {
			entities[e.ID] = &foundryv1.FoundryReviewEntity{Type: e.Label, EntityKey: e.EntityKey, NormName: e.NormName, Name: e.Name}
		}
	}
	concerned := map[int64][]*foundryv1.FoundryReviewEntity{}
	for _, edge := range response.Concerns {
		if e, ok := entities[edge.To]; ok && !slices.Contains(concerned[edge.From], e) {
			concerned[edge.From] = append(concerned[edge.From], e)
		}
	}
	// Whether a conflict can be approved is its link's: read the load's
	// schema once, only when one is listed.
	var oneValued func(link string) bool
	// Where each held statement a release settles is, and which review of
	// the page it is.
	var (
		places []claimPlace
		heldAt []int
	)
	for _, item := range response.Items {
		r := foundryReviewToProto(item)
		var nodeID int64
		if json.Unmarshal(item["$id"], &nodeID) == nil {
			r.Entities = concerned[nodeID]
		}
		if r.GetReason() == "conflict" && r.GetSettle() == foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE {
			if oneValued == nil {
				ontologyTOML, err := s.loadOntologyTOML(ctx, o.ID, load.VersionID)
				if err != nil {
					return nil, err
				}
				oneValued = func(link string) bool {
					one, err := foundrymodel.FoundryOneValuedLink(ontologyTOML, link)
					return err == nil && one
				}
			}
			if !oneValued(r.GetLink()) {
				r.Settle = foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_UNSPECIFIED
			}
		}
		if r.GetSettle() == foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE {
			if place, ok := placeOf(item); ok {
				places, heldAt = append(places, place), append(heldAt, len(result.Reviews))
			}
		}
		result.Reviews = append(result.Reviews, r)
	}
	// A release names its claim's place, not its statement: one of two
	// statements there is one the engine refuses, and settle refuses first.
	// Here it only says so ahead of time, so a read of it that fails leaves
	// the page as it listed before: settle reads it again, and refuses.
	double, err := s.twoReadings(ctx, o, load.ID, places)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		log.From(ctx).Warn("reviews: the statements at held claims' places could not be read; the page lists without them",
			"ontology", o.ID, "places", len(places), "err", err)
		double = nil
	}
	for i, place := range places {
		if double[place] {
			result.Reviews[heldAt[i]].NotApprovable = notApprovableTwoReadings
		}
	}
	return result, nil
}

// claimPlace is where a held claim is: its document, its claim's key and
// its quote's place there. A release and a reject name it, not the
// statement read at it.
type claimPlace struct {
	doc, key            string
	section, start, end int64
}

// placeOf is the place of a held claim's review, false for a record without
// a document, a claim key or its place.
func placeOf(item map[string]json.RawMessage) (claimPlace, bool) {
	place := claimPlace{doc: text(item, "doc_id"), key: text(item, "claim_key")}
	for key, at := range map[string]*int64{"section": &place.section, "start": &place.start, "end": &place.end} {
		var n *int64
		if json.Unmarshal(item[key], &n) != nil || n == nil || *n < 0 {
			return claimPlace{}, false
		}
		*at = *n
	}
	return place, place.doc != "" && place.key != ""
}

// twoReadings says which of places hold two statements: the load's reviews
// of each place's claim key (which names its document too), read 50 keys a
// read by the engine's index of held claims by claim key, at most
// maxPlaceReviews reviews a read, state more than one thing there (no
// statement counts as one), as the review cards index tells such a claim
// (reviewcards.Build). The engine refuses a release at such a place
// (differs): a release names the place, so it can't say which statement it
// approves. Past a read's limit only the places already seen double are
// true, and the engine's refusal stands for the rest. No places, no read.
func (s *Service) twoReadings(ctx context.Context, o *foundrymodel.FoundryOntology, loadID string, places []claimPlace) (map[claimPlace]bool, error) {
	double := map[claimPlace]bool{}
	var keys []string
	for _, place := range places {
		if !slices.Contains(keys, place.key) {
			keys = append(keys, place.key)
		}
	}
	for chunk := range slices.Chunk(keys, maxReviewKeys) {
		rows, err := s.foundryLimitedRead(ctx, o, loadID, map[string]string{"$label": "FoundryReview"}, "claim_key", chunk, placeProperties, maxPlaceReviews+1)
		if err != nil {
			return nil, err
		}
		if len(rows) > maxPlaceReviews {
			log.From(ctx).Warn("reviews: claim keys have more reviews in the load than one read returns; the engine refuses a release the rest would",
				"ontology", o.ID, "claim_keys", len(chunk), "reviews", maxPlaceReviews)
			rows = rows[:maxPlaceReviews]
		}
		stated := map[claimPlace][]string{}
		for _, row := range rows {
			place, ok := placeOf(row)
			if !ok {
				continue
			}
			if statement := text(row, "statement"); !slices.Contains(stated[place], statement) {
				stated[place] = append(stated[place], statement)
			}
		}
		for place, statements := range stated {
			if len(statements) > 1 {
				double[place] = true
			}
		}
	}
	return double, nil
}

// eqConstant is a predicate of property equal to a string.
func eqConstant(property, value string) map[string]any {
	return map[string]any{"eq": map[string]any{"left": map[string]string{"property": property}, "right": map[string]any{"constant": map[string]string{"string": value}}}}
}

// foundryReviewToProto reads a review's record, nothing of which is trusted,
// and says what settles it as SettleFoundryReview reads it.
func foundryReviewToProto(item map[string]json.RawMessage) *foundryv1.FoundryReview {
	text := func(key string) string { var s string; _ = json.Unmarshal(item[key], &s); return s }
	if text("chunk_key") != "" {
		return rowReviewToProto(item)
	}
	offset := func(key string) (int64, bool) {
		var n *int64
		if json.Unmarshal(item[key], &n) != nil || n == nil || *n < 0 {
			return 0, false
		}
		return *n, true
	}
	r := &foundryv1.FoundryReview{
		ReviewKey: text("review_key"), Reason: text("reason"), Type: text("type"), DocId: text("doc_id"), Quote: text("quote"),
		NormName: text("norm_name"), EntityKey: text("entity_key"), Prop: text("prop"), Link: text("suggested_link"), StatementJson: text("statement"),
	}
	section, okSection := offset("section")
	start, okStart := offset("start")
	end, okEnd := offset("end")
	if okSection && okStart && okEnd {
		r.Span = &foundryv1.FoundryReviewSpan{Section: section, Start: start, End: end}
	}
	var candidates []any
	_ = json.Unmarshal(item["candidates"], &candidates)
	for _, c := range candidates {
		if key, ok := c.(string); ok && key != "" && !slices.Contains(r.Candidates, key) {
			r.Candidates = append(r.Candidates, key)
		}
	}
	// The engine's PropQuote records, as JSON text.
	var quotes []struct {
		Value json.RawMessage `json:"value"`
		DocID string          `json:"doc_id"`
		Quote string          `json:"quote"`
	}
	if values := text("values"); values != "" && json.Unmarshal([]byte(values), &quotes) == nil {
		for _, q := range quotes {
			if len(q.Value) > 0 {
				r.Values = append(r.Values, &foundryv1.FoundryReviewValue{ValueJson: string(q.Value), DocId: q.DocID, Quote: q.Quote})
			}
		}
	}
	// A property value held back for a person: the review's own, as its
	// document's one value, which a prop decision takes, or another, and
	// which a reject says is wrong by its hash.
	if raw := item["value"]; r.Reason == "attribute_low_confidence" && len(r.Values) == 0 && scalarJSON(raw) {
		r.Values = []*foundryv1.FoundryReviewValue{{ValueJson: string(raw), DocId: r.DocId, Quote: r.Quote}}
	}
	var confidence *float64
	if json.Unmarshal(item["confidence"], &confidence) == nil && confidence != nil && *confidence >= 0 && *confidence <= 1 {
		r.Confidence = confidence
	}
	if r.Link != "" && r.StatementJson != "" {
		r.StatementHash = foundrymodel.FoundryStatementHash(r.Link, r.StatementJson)
	}
	stale := foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_STALE
	switch reason := r.Reason; {
	case r.ReviewKey == "":
		r.Settle = stale
	case resolveReasons[reason]:
		r.Settle = foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RESOLVE
		if r.Type == "" || r.DocId == "" || r.NormName == "" {
			r.Settle = stale
		}
	case reason == "prop_conflict":
		r.Settle = foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_PROP
		if r.Type == "" || r.EntityKey == "" || r.Prop == "" {
			r.Settle = stale
		}
	case reason == "attribute_low_confidence":
		r.Settle = foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_PROP
		if held := heldValueOf(item); held != nil {
			r.StatementHash = held.Hash()
		} else {
			r.Settle = stale
		}
	case reason == "conflict" && r.StatementJson == "":
		// Written before claims kept statements: never one a person settles.
	case heldReasons[reason]:
		r.Settle = foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_RELEASE
		if r.DocId == "" || text("claim_key") == "" || r.Span == nil || r.StatementHash == "" {
			r.Settle = stale
		}
	}
	return r
}

// heldValueOf is the value the review of one held back for a person
// (attribute_low_confidence) says all settling it reads: whose and which
// property's it is, the value read, and its claim and place in its document.
// Nil for any other review, and for one that doesn't name whose value it is,
// which settles nothing.
func heldValueOf(item map[string]json.RawMessage) *foundrymodel.FoundryHeldValue {
	var section, start, end *uint32
	for key, at := range map[string]**uint32{"section": &section, "start": &start, "end": &end} {
		if json.Unmarshal(item[key], at) != nil || *at == nil {
			return nil
		}
	}
	h := &foundrymodel.FoundryHeldValue{Type: text(item, "type"), EntityKey: text(item, "entity_key"), Prop: text(item, "prop"),
		DocID: text(item, "doc_id"), ClaimKey: text(item, "claim_key"), Span: foundrymodel.FoundryClaimSpan{Section: *section, Start: *start, End: *end}}
	if text(item, "reason") != "attribute_low_confidence" || h.Type == "" || h.EntityKey == "" || h.Prop == "" || h.DocID == "" || h.ClaimKey == "" ||
		h.Span.Start >= h.Span.End || !scalarJSON(item["value"]) {
		return nil
	}
	return h
}

// rowReasonName is a reason of the engine's a row's fact was held for, as a
// row review's reason carries it.
var rowReasonName = regexp.MustCompile(`^[a-z_]{1,40}$`)

// rowReviewToProto reads a table row's review (the engine's ReviewRecord,
// kept as JSON in item), nothing of which is trusted: what a mapping's row
// stated that the load didn't write. It says why in reason: row_dangling
// (its fact names an entity the load doesn't hold), row_missing_entity (the
// entity its row only adds to isn't in the load), row_prop_conflict (its row
// gives a property another value than the load holds), row_ and the reason
// its fact was held for as any stated fact is (row_conflict), or
// row_unreadable for a record that is missing, over maxRowItemBytes or of
// no shape read here. No decision settles one, so settle is unspecified and
// nothing a decision reads is set. A row of People enrichment keeps neither
// its key, the provider's profile id, nor its value: a caller keeps what a
// list returns, past a purge of the profiles.
func rowReviewToProto(item map[string]json.RawMessage) *foundryv1.FoundryReview {
	row := &foundryv1.FoundryReviewRow{RowKey: text(item, "row_key")}
	r := &foundryv1.FoundryReview{ReviewKey: text(item, "review_key"), Reason: "row_unreadable", Row: row}
	kinds := []string{"fact", "prop", "entity"}
	if kind := text(item, "kind"); slices.Contains(kinds, kind) {
		row.Kind = kind
	}
	// <pass>, <source id>, <mapping> and <row key> joined by U+001F: a row's
	// key may hold one itself, so it is read from its own property.
	if parts := strings.SplitN(text(item, "row_source"), "\x1f", 4); len(parts) == 4 {
		row.SourceId, row.Mapping = parts[1], parts[2]
	}
	enrichment := row.SourceId == engine.EnrichmentSourceID
	if enrichment {
		row.RowKey = ""
	}
	var record struct {
		Kind string `json:"kind"`
		Fact *struct {
			Link    string          `json:"link"`
			Subject json.RawMessage `json:"subject_key"`
			Object  json.RawMessage `json:"object_key"`
		} `json:"fact"`
		Reason json.RawMessage `json:"reason"`
		Entity json.RawMessage `json:"entity"`
		Prop   string          `json:"prop"`
		Value  json.RawMessage `json:"value"`
		Key    json.RawMessage `json:"key"`
	}
	if raw := text(item, "item"); raw == "" || len(raw) > maxRowItemBytes || json.Unmarshal([]byte(raw), &record) != nil ||
		!slices.Contains(kinds, record.Kind) {
		return r
	}
	row.Kind = record.Kind
	switch {
	case record.Kind == "entity":
		r.Reason, row.WaitsFor = "row_missing_entity", rowEntity(record.Key)
	case record.Kind == "prop":
		r.Reason, row.WaitsFor, row.Prop = "row_prop_conflict", rowEntity(record.Entity), record.Prop
		if !enrichment && len(record.Value) <= maxRowValueBytes {
			row.ValueJson = string(record.Value)
		}
	case record.Fact != nil:
		row.Link, row.Subject, row.Object = record.Fact.Link, rowEntity(record.Fact.Subject), rowEntity(record.Fact.Object)
		// Held as any stated fact is, it waits on its subject, whose facts
		// and properties decide it; dangling, on the entity it names.
		row.WaitsFor = rowEntity(record.Fact.Subject)
		// The engine's RowReason: {dangling: {entity}} or {review: reason}.
		var why map[string]json.RawMessage
		if json.Unmarshal(record.Reason, &why) != nil || len(why) != 1 {
			break
		}
		if dangling, ok := why["dangling"]; ok {
			var names struct {
				Entity json.RawMessage `json:"entity"`
			}
			if json.Unmarshal(dangling, &names) == nil {
				r.Reason, row.WaitsFor = "row_dangling", rowEntity(names.Entity)
			}
			break
		}
		// The engine's ReviewReason: its name, or an object of its name
		// alone with what it says.
		var name string
		var named map[string]json.RawMessage
		switch held := why["review"]; {
		case json.Unmarshal(held, &name) == nil:
		case json.Unmarshal(held, &named) == nil && len(named) == 1:
			for key := range named {
				name = key
			}
		}
		if rowReasonName.MatchString(name) {
			r.Reason = "row_" + name
		}
	}
	return r
}

// rowEntity is an entity a row's record names, as the engine writes its
// identity ({type, key} or {type, norm_name}): nil for one that names no
// type or not exactly one of the two.
func rowEntity(raw json.RawMessage) *foundryv1.FoundryReviewEntity {
	var e struct {
		Type     string `json:"type"`
		Key      string `json:"key"`
		NormName string `json:"norm_name"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &e) != nil || e.Type == "" || (e.Key != "") == (e.NormName != "") {
		return nil
	}
	return &foundryv1.FoundryReviewEntity{Type: e.Type, EntityKey: e.Key, NormName: e.NormName}
}

// scalarJSON is whether raw is one JSON string, number or boolean: what a
// property's value is.
func scalarJSON(raw json.RawMessage) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil || decoder.More() {
		return false
	}
	switch value.(type) {
	case string, json.Number, bool:
		return true
	}
	return false
}
