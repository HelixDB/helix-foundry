package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

type decisionStore struct {
	foundrystore.Unimplemented
	ontology *foundrymodel.FoundryOntology
	load     *foundrymodel.FoundryLoad
	version  *foundrymodel.OntologyVersion
	rows     []*foundrymodel.FoundryReviewDecision
	saved    []*foundrymodel.FoundryReviewDecision
	saveErr  error
	deleted  string
	// releasedTo is the load a release, a value or a resolve was read from,
	// and resends the resend jobs a settle and DeleteFoundryReviewDecision
	// were handed; rejectedOn is the load a reject was read from; applied is
	// what ListFoundryDecisionsApplied answers.
	releasedTo string
	rejectedOn string
	resends    []*foundrymodel.FoundryGraphJob
	applied    map[string]foundrymodel.FoundryDecisionApplied
	// labels are what SaveFoundryReviewLabel kept, labelErr what it fails
	// with.
	labels   []*foundrymodel.FoundryReviewLabel
	labelErr error
	// firstApprover, when set, is who a release's settle says approved
	// the statement first, as the store keeps them.
	firstApprover string
	// asking is the documents a resolve was handed besides its own, and
	// askingReviews what the read of a name's reviews answers.
	asking        []string
	askingReviews string
	// askingOf is the documents each resolve was handed, by its document.
	askingOf map[string][]string
	// batches are the sizes of the batches settled, expectOpen the last's;
	// decidedBy is who decided first when saveErr says another did.
	batches    []int
	expectOpen bool
	decidedBy  *foundrymodel.FoundryReviewDecision
	// held are the held values the items settled were read from, nil for an
	// item of anything else.
	held []*foundrymodel.FoundryHeldValue
	// queries are the graph's reads so far, and readsAtSave how many there
	// were when the batch was saved.
	queries     *[]string
	readsAtSave int
}

func (s *decisionStore) GetFoundryOntology(_ context.Context, ws, id string) (*foundrymodel.FoundryOntology, error) {
	if s.ontology.WorkspaceID != ws || s.ontology.ID != id {
		return nil, foundrystore.ErrNotFound
	}
	return s.ontology, nil
}
func (s *decisionStore) GetFoundryLoad(_ context.Context, o, id string) (*foundrymodel.FoundryLoad, error) {
	if s.load == nil || o != s.ontology.ID || id != s.load.ID {
		return nil, foundrystore.ErrNotFound
	}
	return s.load, nil
}
func (s *decisionStore) GetOntologyVersion(_ context.Context, o, id string) (*foundrymodel.OntologyVersion, error) {
	if o != s.ontology.ID || id != s.version.ID {
		return nil, foundrystore.ErrNotFound
	}
	return s.version, nil
}

// SettleFoundryReviews settles each item as the store would here, where the
// load each was read from is current: a resolve of a name the load asks
// about, a value and a release apply to that load by resend; a name it links
// already is the next load's; a reject is only saved. saveErr refuses each
// item with it, as the store refuses an item (a stale load, the value cap,
// another person's decision), or fails the batch with any other error.
func (s *decisionStore) SettleFoundryReviews(_ context.Context, ws, o, load string, items []*foundrymodel.FoundrySettle, expectOpen bool,
	resend *foundrymodel.FoundryGraphJob) ([]*foundrymodel.FoundrySettleRefusal, bool, error) {
	if ws != s.ontology.WorkspaceID || o != s.ontology.ID {
		return nil, false, foundrystore.ErrNotFound
	}
	if s.queries != nil {
		s.readsAtSave = len(*s.queries)
	}
	s.batches, s.expectOpen = append(s.batches, len(items)), expectOpen
	refusals := make([]*foundrymodel.FoundrySettleRefusal, len(items))
	owes := false
	for i, it := range items {
		if err := it.Validate(); err != nil {
			return nil, false, err
		}
		switch {
		case errors.Is(s.saveErr, foundrystore.ErrConflict):
			refusals[i] = &foundrymodel.FoundrySettleRefusal{Reason: foundrymodel.FoundrySettleStale, Err: s.saveErr}
			continue
		case errors.Is(s.saveErr, foundrystore.FoundryValueDecisionsFull):
			refusals[i] = &foundrymodel.FoundrySettleRefusal{Reason: foundrymodel.FoundrySettleFull, Err: s.saveErr}
			continue
		case errors.Is(s.saveErr, foundrystore.FoundryValueDecided):
			refusals[i] = &foundrymodel.FoundrySettleRefusal{Reason: foundrymodel.FoundrySettleInvalid, Err: s.saveErr}
			continue
		case errors.Is(s.saveErr, foundrystore.FoundryReviewDecidedElsewhere):
			refusals[i] = &foundrymodel.FoundrySettleRefusal{Reason: foundrymodel.FoundrySettleDecided, Err: s.saveErr, Decided: s.decidedBy}
			continue
		case s.saveErr != nil:
			return nil, false, s.saveErr
		}
		d := it.D
		d.DecidedAt = time.Now()
		switch d.Kind {
		case foundrymodel.FoundryReviewReject:
			s.rejectedOn = load
		case foundrymodel.FoundryReviewResolve:
			s.releasedTo = load
			if asking, ok := it.Name.(foundrymodel.FoundryNameAsking); ok {
				d.Applied = &foundrymodel.FoundryDecisionApplied{Status: foundrymodel.FoundryReleasePending}
				s.asking, owes = asking.Documents, true
				if s.askingOf == nil {
					s.askingOf = map[string][]string{}
				}
				s.askingOf[*d.DocID] = asking.Documents
			}
		default:
			d.Applied = &foundrymodel.FoundryDecisionApplied{Status: foundrymodel.FoundryReleasePending}
			if s.firstApprover != "" && d.Kind == foundrymodel.FoundryReviewRelease {
				d.DecidedByUserID, d.Drawn = s.firstApprover, nil
			}
			s.releasedTo, owes = load, true
		}
		s.saved, s.held = append(s.saved, d), append(s.held, it.Held)
	}
	if owes {
		s.resends = append(s.resends, resend)
	}
	return refusals, owes, nil
}
func (s *decisionStore) ListFoundryDecisionsApplied(_ context.Context, o string, ids []string) (map[string]foundrymodel.FoundryDecisionApplied, error) {
	if o != s.ontology.ID {
		panic("wrong ontology")
	}
	return s.applied, nil
}
func (s *decisionStore) ListFoundryShownDecisions(_ context.Context, o, after string, limit int) ([]*foundrymodel.FoundryReviewDecision, error) {
	if o != s.ontology.ID {
		panic("wrong ontology")
	}
	return s.rows, nil
}

// ListFoundryReviewDecisions lists the saved decisions alone: no withdraw.
func (s *decisionStore) ListFoundryReviewDecisions(_ context.Context, o, after string, docs []string, limit int) ([]*foundrymodel.FoundryReviewDecision, error) {
	if o != s.ontology.ID {
		panic("wrong ontology")
	}
	var saved []*foundrymodel.FoundryReviewDecision
	for _, d := range s.rows {
		if d.Kind != foundrymodel.FoundryReviewWithdraw {
			saved = append(saved, d)
		}
	}
	return saved, nil
}
func (s *decisionStore) DeleteFoundryReviewDecision(_ context.Context, ws, o, id string, resend *foundrymodel.FoundryGraphJob) error {
	if ws != s.ontology.WorkspaceID || o != s.ontology.ID {
		panic("wrong ontology")
	}
	if id == "missing" {
		return foundrystore.ErrNotFound
	}
	s.deleted, s.resends = id, append(s.resends, resend)
	return nil
}

// graphFunc is a ports.GraphReader of one function.
type graphFunc func(ctx context.Context, tenantID string, query []byte) (int, []byte, error)

func (f graphFunc) ReadQuery(ctx context.Context, tenantID string, query []byte) (int, []byte, error) {
	return f(ctx, tenantID, query)
}

// reviewer is user-a, who settles the reviews of workspace-a.
var reviewer = ports.Actor{Source: ports.SourceUser, UserID: "user-a"}

// reviewService has workspace-a's ontology o, loaded into tenant-a, whose
// graph answers review to the first read and finds customer-1 after.
func reviewService(t *testing.T, review string) (*Service, *decisionStore, *[]string) {
	t.Helper()
	queries := []string{}
	current := "load-1"
	def, _ := json.Marshal(engine.Definition{OntologyTOML: "[types.Customer]\nkey = [\"id\"]\nprops = { name = \"string\", amount = \"float\" }\n" +
		"[links.promised_to]\nfrom = \"Commitment\"\nto = \"Account\"\ncardinality = \"one\"\n" +
		"[links.partner_of]\nfrom = \"Account\"\nto = \"Account\"\n"})
	db := &decisionStore{ontology: &foundrymodel.FoundryOntology{ID: "o", WorkspaceID: "workspace-a", TenantID: "tenant-a", CurrentLoadID: &current}, load: &foundrymodel.FoundryLoad{ID: current, VersionID: "v", Status: foundrymodel.FoundryLoadReady}, version: &foundrymodel.OntologyVersion{ID: "v", Definition: def}}
	graph := graphFunc(func(ctx context.Context, tenantID string, query []byte) (int, []byte, error) {
		queries = append(queries, string(query))
		if tenantID != "tenant-a" {
			t.Errorf("wrong tenant: %s", tenantID)
		}
		if a, _ := ports.ActorFrom(ctx); a.UserID != reviewer.UserID {
			t.Errorf("read as %+v, not the reviewer", a)
		}
		response := review
		switch {
		case strings.Contains(string(query), placesRead):
			// What is stated at claims' places (twoReadings): the reviews again.
		case strings.Contains(string(query), `{"left":{"property":"review_key"}`):
			// A settle's read of reviews by key.
			response = keyed(review)
		case strings.Contains(string(query), `"properties":["doc_id","reason","entity_key"]`):
			response = cmp.Or(db.askingReviews, `{"items":[]}`)
		case len(queries) > 1:
			response = `{"items":[{"entity_key":"customer-1"}]}`
		}
		return 200, []byte(response), nil
	})
	db.queries = &queries
	return &Service{deps: &runtimeDeps{DB: db, Graph: graph}}, db, &queries
}

// placesRead is what a read of the reviews at claims' places asks for
// (twoReadings), which the fake graphs know it by.
const placesRead = `"properties":["doc_id","claim_key","section","start","end","statement"]`

// keyed is a graph's answer of reviews with each review's key, review-1
// where it has none, as the load stores it: a settle maps reviews back by
// key. An answer that isn't one is left as it is.
func keyed(answer string) string {
	var out map[string]json.RawMessage
	var items []map[string]any
	if json.Unmarshal([]byte(answer), &out) != nil || json.Unmarshal(out["items"], &items) != nil {
		return answer
	}
	for _, item := range items {
		if _, ok := item["review_key"]; !ok {
			item["review_key"] = "review-1"
		}
	}
	out["items"], _ = json.Marshal(items)
	raw, _ := json.Marshal(out)
	return string(raw)
}

func resolveChoice(key string) *foundryv1.FoundryReviewChoice {
	return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Resolve{Resolve: &foundryv1.FoundryResolveChoice{Target: &foundryv1.FoundryResolveChoice_EntityKey{EntityKey: key}}}}
}
func noneChoice() *foundryv1.FoundryReviewChoice {
	return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Resolve{Resolve: &foundryv1.FoundryResolveChoice{Target: &foundryv1.FoundryResolveChoice_NotInData{NotInData: true}}}}
}
func propChoice(v *foundryv1.FoundryPropValue) *foundryv1.FoundryReviewChoice {
	return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Prop{Prop: v}}
}
func propText(s string) *foundryv1.FoundryPropValue {
	return &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Text{Text: s}}
}
func propInteger(n int64) *foundryv1.FoundryPropValue {
	return &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Integer{Integer: n}}
}
func propNumber(f float64) *foundryv1.FoundryPropValue {
	return &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Number{Number: f}}
}
func propBoolean(b bool) *foundryv1.FoundryPropValue {
	return &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Boolean{Boolean: b}}
}
func propNull() *foundryv1.FoundryPropValue {
	return &foundryv1.FoundryPropValue{Value: &foundryv1.FoundryPropValue_Null{}}
}
func rejectChoice(hash string) *foundryv1.FoundryReviewChoice {
	return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Reject{Reject: &foundryv1.FoundryRejectChoice{StatementHash: hash}}}
}

func releaseChoice(hash string) *foundryv1.FoundryReviewChoice {
	return &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Release{Release: &foundryv1.FoundryReleaseChoice{StatementHash: hash}}}
}

const testStatement = `{"subject":{"type":"Commitment","name":"support"},"object":{"type":"Account","name":"Acme"},"props":{}}`

var (
	testClaimKey = strings.Repeat("ab", 32)
	testRead     = foundrymodel.FoundryStatementHash("promised_to", testStatement)
)

// heldReview is a held claim of reason, as the load stores it, at a place.
func heldReview(reason, claimKey string) string {
	return heldStatement(reason, claimKey, testStatement)
}

// heldStatement is a held claim stating statement.
func heldStatement(reason, claimKey, statement string) string {
	stored, _ := json.Marshal(statement)
	return `{"items":[{"reason":"` + reason + `","doc_id":"doc-a","claim_key":"` + claimKey + `","section":2,"start":10,"end":25,"suggested_link":"promised_to","statement":` + string(stored) + `}]}`
}

// heldValue is a value of customer-1's prop held back for a person, as the
// load stores it.
func heldValue(prop, value string) string {
	return `{"items":[{"reason":"attribute_low_confidence","type":"Customer","entity_key":"customer-1","prop":"` + prop + `","value":` + value +
		`,"doc_id":"doc-a","claim_key":"` + testClaimKey + `","section":2,"start":10,"end":25,"confidence":0.7,"quote":"billed in GBP"}]}`
}

func settleRequest(choice *foundryv1.FoundryReviewChoice) *foundryv1.SettleFoundryReviewRequest {
	return &foundryv1.SettleFoundryReviewRequest{WorkspaceId: "workspace-a", OntologyId: "o", ReviewId: "review-1", Decision: choice}
}

func TestSettleFoundryReview(t *testing.T) {
	for _, reason := range []string{"unresolved", "ambiguous", "collision", "identifier_conflict", "adjudicated", "legal_form", "part_name", "own_name"} {
		for _, choice := range []*foundryv1.FoundryReviewChoice{resolveChoice("customer-1"), noneChoice()} {
			t.Run(reason+choice.String(), func(t *testing.T) {
				review := `{"items":[{"reason":"` + reason + `","type":"Customer","doc_id":"doc-a","norm_name":"variant","entity_key":"previous-link","confidence":0.98}]}`
				s, db, queries := reviewService(t, review)
				out, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(choice))
				if err != nil {
					t.Fatal(err)
				}
				if len(db.saved) != 1 || out.Decision.DocId == nil || *out.Decision.DocId != "doc-a" || out.Decision.GetType() != "Customer" || out.Decision.GetDecidedByUserId() != "user-a" {
					t.Fatalf("%+v saved %v", out, db.saved)
				}
				if (out.Decision.EntityKey == nil) != (choice.GetResolve().GetNotInData()) {
					t.Fatalf("bad choice: %+v", out.Decision)
				}
				if !choice.GetResolve().GetNotInData() && out.Decision.GetEntityKey() != choice.GetResolve().GetEntityKey() {
					t.Fatalf("kept the previous adjudicated target: %+v", out.Decision)
				}
				for _, q := range *queries {
					if !strings.Contains(q, `"request_type":"read"`) || !strings.Contains(q, `"foundry_load"`) || !strings.Contains(q, `"load-1"`) {
						t.Fatalf("unscoped read %s", q)
					}
				}
				// A name the load links to no one applies at once (contract
				// 4.22.0): to the load its review was read from, by a resend job
				// the person asked for. One it links already is the next load's:
				// the engine would say bound.
				asks := reason == "unresolved" || reason == "ambiguous" || reason == "collision" || reason == "identifier_conflict"
				if asks && (db.releasedTo != "load-1" || len(db.resends) != 1 || db.resends[0].RequestedByUserID == nil ||
					out.Decision.GetApplied().GetStatus() != "pending") {
					t.Fatalf("applied to %q by %+v: %+v", db.releasedTo, db.resends, out.Decision.GetApplied())
				}
				if !asks && (db.releasedTo != "load-1" || len(db.resends) != 0 || out.Decision.Applied != nil) {
					t.Fatalf("%s applied at once: %+v %+v", reason, db.resends, out.Decision.GetApplied())
				}
			})
		}
	}
	// A chosen entity is an alias of every document: the documents whose
	// reviews still ask about the name go again with it, each once; a linked
	// review, another reason and a review with no document don't. "Not in
	// data" carries nothing, and reads no other review.
	t.Run("an alias's documents", func(t *testing.T) {
		review := `{"items":[{"reason":"unresolved","type":"Customer","doc_id":"doc-a","norm_name":"variant"}]}`
		s, db, queries := reviewService(t, review)
		db.askingReviews = `{"items":[{"doc_id":"doc-b","reason":"unresolved"},{"doc_id":"doc-b","reason":"ambiguous"},` +
			`{"doc_id":"doc-c","reason":"collision","entity_key":null},{"doc_id":"doc-d","reason":"unresolved","entity_key":"x"},` +
			`{"doc_id":"doc-e","reason":"adjudicated"},{"reason":"unresolved"},{"doc_id":"doc-f","reason":"identifier_conflict"}]}`
		if _, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(resolveChoice("customer-1"))); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(db.asking, []string{"doc-b", "doc-c", "doc-f"}) {
			t.Fatalf("asking %v", db.asking)
		}
		last := (*queries)[len(*queries)-1]
		for _, want := range []string{`"norm_name"`, `"variant"`, `"FoundryReview"`, `"load-1"`, `"Customer"`} {
			if !strings.Contains(last, want) {
				t.Fatalf("the read of the name's reviews lacks %s: %s", want, last)
			}
		}
		s, db, queries = reviewService(t, review)
		db.askingReviews = `{"items":[{"doc_id":"doc-b","reason":"unresolved"}]}`
		if _, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(noneChoice())); err != nil {
			t.Fatal(err)
		}
		if len(db.asking) != 0 || len(*queries) != 1 {
			t.Fatalf("not in data: asking %v after %d reads", db.asking, len(*queries))
		}
	})
	for _, value := range []*foundryv1.FoundryPropValue{propText("Chosen"), propNull()} {
		s, db, _ := reviewService(t, `{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"name"}]}`)
		out, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(propChoice(value)))
		if err != nil {
			t.Fatal(err)
		}
		if len(db.saved) != 1 || out.Decision.Kind != "prop" || out.Decision.GetProp() != "name" || out.Decision.Value == nil {
			t.Fatalf("%+v", out)
		}
		if db.saved[0].DocumentIDs != nil {
			t.Fatalf("a review that quotes nothing records no documents: %v", db.saved[0].DocumentIDs)
		}
		// A value applies at once, as an approval does: to the load its
		// review was read from, by a resend job the person asked for, and
		// the answer says it waits.
		if db.releasedTo != "load-1" || len(db.resends) != 1 || db.resends[0].ID == "" || db.resends[0].RequestedByUserID == nil ||
			*db.resends[0].RequestedByUserID != reviewer.UserID {
			t.Fatalf("applied to %q by %+v", db.releasedTo, db.resends)
		}
		if a := out.Decision.GetApplied(); a.GetStatus() != "pending" || a.GetReason() != "" || a.GetAt() != nil {
			t.Fatalf("applied %+v", a)
		}
	}
	// The documents its quotes come from are recorded with it, once each:
	// a grantee covers the value only by covering them.
	quotes := `[{"value":"A","doc_id":"doc-a","quote":"A","span":{"section":0,"start":0,"end":1}},` +
		`{"value":"B","doc_id":"doc-b","quote":"B","span":{"section":1,"start":0,"end":1}},{"value":"A","doc_id":"doc-a"},{"value":"C"}]`
	values, _ := json.Marshal(quotes)
	s, db, _ := reviewService(t, `{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"name","values":`+string(values)+`}]}`)
	if _, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(propChoice(propText("A")))); err != nil {
		t.Fatal(err)
	}
	if got := db.saved[0].DocumentIDs; !slices.Equal(got, []string{"doc-a", "doc-b"}) {
		t.Fatalf("recorded %v", got)
	}
}

// A person's approval of a held claim names its document and its key, no type,
// and reads nothing of the load's entities: only the review, and what else
// is stated at its place, by its claim key. From contract 4.14.0 that takes
// a claim held as conflicting with what a link that holds one value holds:
// promised_to is one.
func TestSettleHeldClaim(t *testing.T) {
	for _, reason := range []string{"low_confidence", "unverified", "conflict"} {
		s, db, queries := reviewService(t, heldReview(reason, testClaimKey))
		out, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(releaseChoice(testRead)))
		if err != nil {
			t.Fatal(err)
		}
		d := out.Decision
		if d.GetStatementHash() != testRead {
			t.Fatalf("not bound to what was read: %+v", d)
		}
		if len(db.saved) != 1 || d.Kind != "release" || d.GetType() != "" || d.GetDocId() != "doc-a" || d.GetClaimKey() != testClaimKey || d.EntityKey != nil {
			t.Fatalf("%+v saved %v", d, db.saved)
		}
		if d.ClaimSection == nil || d.GetClaimSection() != 2 || d.GetClaimStart() != 10 || d.GetClaimEnd() != 25 {
			t.Fatalf("not pinned to its place: %+v", d)
		}
		if len(*queries) != 2 {
			t.Fatalf("read %d times: %v", len(*queries), *queries)
		}
		places := (*queries)[1]
		for _, part := range []string{placesRead, `"foundry_load"`, `"load-1"`, `"FoundryReview"`, `{"left":{"property":"claim_key"},"right":{"constant":{"string":"` + testClaimKey + `"}}}`,
			`"count":{"literal":1001}`} {
			if !strings.Contains(places, part) {
				t.Fatalf("the read of its place %s lacks %s", places, part)
			}
		}
		if db.readsAtSave != 2 {
			t.Fatalf("saved after %d reads", db.readsAtSave)
		}
		// It applies at once: to the load its review was read from, by a
		// resend job the person asked for, and the answer says it waits.
		if db.releasedTo != "load-1" || len(db.resends) != 1 || db.resends[0].ID == "" || db.resends[0].RequestedByUserID == nil ||
			*db.resends[0].RequestedByUserID != reviewer.UserID {
			t.Fatalf("applied to %q by %+v", db.releasedTo, db.resends)
		}
		if a := d.GetApplied(); a.GetStatus() != "pending" || a.GetReason() != "" || a.GetAt() != nil {
			t.Fatalf("applied %+v", a)
		}
	}
}

// A rejection of a held claim names the review as an approval does, bound to
// what the person read, and is only saved: no load is told, no job is
// handed over, and the answer says nothing of a load.
func TestRejectHeldClaim(t *testing.T) {
	for _, reason := range []string{"low_confidence", "unverified", "conflict"} {
		s, db, queries := reviewService(t, heldReview(reason, testClaimKey))
		out, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(rejectChoice(testRead)))
		if err != nil {
			t.Fatal(err)
		}
		d := out.Decision
		if len(db.saved) != 1 || d.Kind != "reject" || d.GetType() != "" || d.GetDocId() != "doc-a" || d.GetClaimKey() != testClaimKey ||
			d.GetStatementHash() != testRead || d.EntityKey != nil || d.GetDecidedByUserId() != "user-a" {
			t.Fatalf("%+v saved %v", d, db.saved)
		}
		if d.ClaimSection == nil || d.GetClaimSection() != 2 || d.GetClaimStart() != 10 || d.GetClaimEnd() != 25 {
			t.Fatalf("not pinned to its place: %+v", d)
		}
		if len(*queries) != 1 {
			t.Fatalf("read %d times: %v", len(*queries), *queries)
		}
		if db.rejectedOn != "load-1" || db.releasedTo != "" || len(db.resends) != 0 || d.Applied != nil {
			t.Fatalf("rejected on %q, released to %q, resends %v, applied %v", db.rejectedOn, db.releasedTo, db.resends, d.Applied)
		}
	}
	// A claim that reads otherwise now is not the one the person rejected,
	// and a load that changed, or wrote the claim since, holds no such review.
	s, db, _ := reviewService(t, heldReview("low_confidence", testClaimKey))
	_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(rejectChoice(strings.Repeat("0", 64))))
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "reads differently now") || len(db.saved) != 0 {
		t.Fatalf("%v", err)
	}
	s, db, _ = reviewService(t, heldReview("low_confidence", testClaimKey))
	db.saveErr = foundrystore.ErrConflict
	_, err = s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(rejectChoice(testRead)))
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "reload the review") {
		t.Fatalf("%v", err)
	}
	// Only a held claim is rejected: a name or a value takes its own decision.
	for _, review := range []string{
		`{"items":[{"reason":"unresolved","type":"Customer","doc_id":"doc-a","norm_name":"variant"}]}`,
		`{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"name"}]}`,
		`{"items":[{"reason":"conflict","doc_id":"doc-a"}]}`,
	} {
		s, db, _ := reviewService(t, review)
		_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(rejectChoice(testRead)))
		if status.Code(err) != codes.InvalidArgument && status.Code(err) != codes.FailedPrecondition || len(db.saved) != 0 {
			t.Fatalf("%s: %v", review, err)
		}
	}
}

// A release names its claim's place, not its statement: where another held
// statement shares the place, the engine can't tell which is approved and
// refuses it, so the settle refuses it first, saving nothing. A reject is
// taken, with no read of the place: it rejects every statement there.
func TestSettleReleaseOfTwoReadings(t *testing.T) {
	ctx := ports.WithActor(context.Background(), reviewer)
	other, _ := json.Marshal(strings.Replace(testStatement, `"props":{}`, `"props":{"term":"24"}`, 1))
	reviews := map[string]string{
		"review-1": heldAt(10),
		"other": fmt.Sprintf(`{"reason":"conflict","doc_id":"doc-a","claim_key":"%s","section":2,"start":10,"end":15,"suggested_link":"promised_to","statement":%s}`,
			testClaimKey, other),
		"alone": heldAt(70),
	}
	s, db, g := batchService(t, reviews)
	_, err := s.SettleFoundryReview(ctx, settleRequest(releaseChoice(testRead)))
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "none of them can be approved in this load") ||
		!strings.Contains(err.Error(), "a reject rejects every statement of the claim at this place") {
		t.Fatalf("a release of one of two readings: %v", err)
	}
	if len(db.saved) != 0 || len(db.resends) != 0 || g.reads["places"] != 1 {
		t.Fatalf("saved %v, resends %v, reads %v", db.saved, db.resends, g.reads)
	}

	s, db, g = batchService(t, reviews)
	out, err := s.SettleFoundryReview(ctx, settleRequest(rejectChoice(testRead)))
	if err != nil || out.Decision.GetKind() != "reject" || len(db.saved) != 1 || g.reads["places"] != 0 {
		t.Fatalf("a reject of one: %v %+v saved %v reads %v", err, out, db.saved, g.reads)
	}

	// In a batch only the release at that place is refused, as invalid: a
	// claim alone at its place is approved, and one read covers the batch.
	s, db, g = batchService(t, reviews)
	batch, err := s.BatchSettleFoundryReviews(ctx, batchRequest(true, settleItem("review-1", releaseChoice(testRead)), settleItem("alone", releaseChoice(testRead))))
	if err != nil {
		t.Fatal(err)
	}
	refused := batch.Results[0].GetRefused()
	if refused.GetReason() != foundryv1.FoundryReviewSettleRefusalReason_FOUNDRY_REVIEW_SETTLE_REFUSAL_REASON_INVALID ||
		!strings.Contains(refused.GetMessage(), "none of them can be approved") {
		t.Fatalf("refused %+v", refused)
	}
	if batch.Results[1].GetDecision().GetKind() != "release" || batch.Results[1].GetDecision().GetClaimStart() != 70 || len(db.saved) != 1 || g.reads["places"] != 1 {
		t.Fatalf("the claim alone: %+v saved %v reads %v", batch.Results[1], db.saved, g.reads)
	}
	// The same statement kept twice at a place is one reading.
	same := map[string]string{"review-1": heldAt(10), "again": heldAt(10)}
	s, db, _ = batchService(t, same)
	if _, err := s.SettleFoundryReview(ctx, settleRequest(releaseChoice(testRead))); err != nil || len(db.saved) != 1 {
		t.Fatalf("one statement twice: %v saved %v", err, db.saved)
	}
}

// A table row's review is no document's: no decision settles it, whatever
// else its record says.
func TestSettleRowReview(t *testing.T) {
	for _, review := range []string{
		`{"items":[{"chunk_key":"c1","kind":"fact","row_key":"7"}]}`,
		`{"items":[{"chunk_key":"c1","kind":"prop","reason":"unresolved","type":"Customer","doc_id":"doc-a","norm_name":"variant"}]}`,
		heldStatement("low_confidence", testClaimKey, testStatement)[:len(`{"items":[{`)] + `"chunk_key":"c1",` + heldStatement("low_confidence", testClaimKey, testStatement)[len(`{"items":[{`):],
	} {
		for _, choice := range []*foundryv1.FoundryReviewChoice{noneChoice(), resolveChoice("customer-1"), propChoice(propText("x")), releaseChoice(testRead), rejectChoice(testRead)} {
			s, db, queries := reviewService(t, review)
			_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(choice))
			if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "no decision settles a table row's review") ||
				!strings.Contains(err.Error(), "the source's rows, its mapping, or the entity it waits for change") {
				t.Fatalf("%s %v: %v", review, choice, err)
			}
			if len(db.saved) != 0 || len(db.batches) != 1 || len(*queries) != 1 || !strings.Contains((*queries)[0], `"chunk_key"`) {
				t.Fatalf("%s: saved %v, batches %v, reads %v", review, db.saved, db.batches, *queries)
			}
		}
	}
}

// The current load changed between the review's read and the settle: its
// reviews are no longer the ones to settle, and the card must be read again.
func TestSettleHeldClaimOnAnotherLoad(t *testing.T) {
	s, db, _ := reviewService(t, heldReview("low_confidence", testClaimKey))
	db.saveErr = foundrystore.ErrConflict
	_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(releaseChoice(testRead)))
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "reload the review") {
		t.Fatalf("%v", err)
	}
}

// A value the current load can't be settled with: its load changed since the
// review was read, or the ontology holds as many value decisions as a load
// can be sent, which the answer says with what to do about it.
func TestSettleValueRefused(t *testing.T) {
	review := `{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"name"}]}`
	for saveErr, want := range map[error]string{
		foundrystore.ErrConflict:               "reload the review",
		foundrystore.FoundryValueDecisionsFull: "10000 value decisions, the most a load can be sent; remove one",
	} {
		s, db, _ := reviewService(t, review)
		db.saveErr = saveErr
		_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(propChoice(propText("Chosen"))))
		if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), want) || len(db.saved) != 0 {
			t.Fatalf("%v: %v", saveErr, err)
		}
	}
}

// What a load did with a document's names comes back as the store keeps
// it, each refusal's reason only on a refusal, with the entities a carried
// name linked.
func TestFoundryExtractionNames(t *testing.T) {
	id := "dec-1"
	out := foundryExtractionProto(&foundrymodel.FoundryDocumentExtraction{
		Status: foundrymodel.FoundryExtractionExtracted, Counts: foundrymodel.FoundryExtractionCounts{ResolvedCarried: 2},
		Names: []foundrymodel.FoundryDocumentName{
			{Decision: foundrymodel.FoundryNameResolve, Type: "Customer", NormName: "acme", DecisionID: &id, Outcome: foundrymodel.FoundryNameWritten},
			{Decision: foundrymodel.FoundryNameAlias, Type: "Customer", NormName: "helio", Outcome: foundrymodel.FoundryNameRefused, Reason: "a_later_reason"},
		},
	})
	reason := "a_later_reason"
	want := []*foundryv1.FoundryDocumentName{
		{Decision: "resolve", Type: "Customer", NormName: "acme", DecisionId: &id, Outcome: "written"},
		{Decision: "alias", Type: "Customer", NormName: "helio", Outcome: "refused", Reason: &reason},
	}
	if out.GetResolvedCarried() != 2 || len(out.GetNames()) != len(want) {
		t.Fatalf("%+v", out)
	}
	for i := range want {
		if !proto.Equal(out.GetNames()[i], want[i]) {
			t.Fatalf("name %d = %+v, want %+v", i, out.GetNames()[i], want[i])
		}
	}
	// The site reads these JSON names.
	raw, err := protojson.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"resolvedCarried":2`, `"normName":"acme"`, `"decisionId":"dec-1"`, `"outcome":"refused"`, `"reason":"a_later_reason"`} {
		if !strings.Contains(strings.ReplaceAll(string(raw), " ", ""), field) {
			t.Fatalf("%s lacks %s", raw, field)
		}
	}
}

// A decision lists what became of it in the current load: nothing for one
// the load's list doesn't hold, pending for one a resend owes (carried over
// or settled there), the engine's reason for one it refused, and applied for
// a value the load was sent.
func TestListFoundryReviewDecisionsApplied(t *testing.T) {
	s, db, _ := reviewService(t, `{}`)
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		db.rows = append(db.rows, &foundrymodel.FoundryReviewDecision{ID: id, Kind: foundrymodel.FoundryReviewResolve, Type: "Customer"})
	}
	db.applied = map[string]foundrymodel.FoundryDecisionApplied{
		"b": {Status: foundrymodel.FoundryReleaseCarried},
		"c": {Status: foundrymodel.FoundryReleaseRefused, Reason: "unresolved", At: &at},
		"d": {Status: foundrymodel.FoundryReleaseWritten, At: &at},
		"e": {},
		"f": {Status: foundrymodel.FoundryReleasePending, Reason: foundrymodel.FoundryReleaseJobFailed},
		"g": {Status: foundrymodel.FoundryReleaseCarried, Reason: foundrymodel.FoundryReleaseJobFailed},
		"h": {Status: foundrymodel.FoundryValueApplied, At: &at},
	}
	out, err := s.ListFoundryReviewDecisions(context.Background(), &foundryv1.ListFoundryReviewDecisionsRequest{WorkspaceId: "workspace-a", OntologyId: "o"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range out.GetDecisions() {
		if d.Applied == nil {
			got[d.GetId()] = "unset"
			continue
		}
		got[d.GetId()] = d.Applied.GetStatus() + "/" + d.Applied.GetReason()
		if (d.Applied.GetAt() != nil) != (d.GetId() == "c" || d.GetId() == "d" || d.GetId() == "h") {
			t.Fatalf("%s at %v", d.GetId(), d.Applied.GetAt())
		}
	}
	// One whose job failed is neither pending nor refused: nothing is coming,
	// and whether it was written isn't known.
	want := map[string]string{"a": "unset", "b": "pending/", "c": "refused/unresolved", "d": "written/", "e": "/",
		"f": "unconfirmed/job_failed", "g": "unconfirmed/job_failed", "h": "applied/"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("applied %v", got)
	}
}

// An approval taken back from the current load (contract 4.16.0) is listed
// as a withdraw, the release as it was sent, with the engine's word on it as
// it came: pending while it waits, unconfirmed when its job failed.
func TestListFoundryReviewDecisionsTakenBack(t *testing.T) {
	s, db, _ := reviewService(t, `{}`)
	key, hash := testClaimKey, foundrymodel.FoundryStatementHash("promised_to", testStatement)
	doc := "doc-1"
	for _, id := range []string{"w1", "w2", "w3", "w4", "w5"} {
		db.rows = append(db.rows, &foundrymodel.FoundryReviewDecision{ID: id, OntologyID: "o", Kind: foundrymodel.FoundryReviewWithdraw,
			DocID: &doc, ClaimKey: &key, ClaimSpan: &foundrymodel.FoundryClaimSpan{Section: 1, Start: 2, End: 9}, StatementHash: &hash,
			DecidedByUserID: "user-a"})
	}
	db.rows = append(db.rows, &foundrymodel.FoundryReviewDecision{ID: "r1", OntologyID: "o", Kind: foundrymodel.FoundryReviewRelease,
		DocID: &doc, ClaimKey: &key, ClaimSpan: &foundrymodel.FoundryClaimSpan{Section: 2, Start: 2, End: 9}, StatementHash: &hash,
		DecidedByUserID: "user-a"})
	db.applied = map[string]foundrymodel.FoundryDecisionApplied{
		"r1": {Status: foundrymodel.FoundryReleaseWritten, TakesBack: true},
		"w1": {Status: foundrymodel.FoundryReleasePending},
		"w2": {Status: foundrymodel.FoundryWithdrawn},
		"w3": {Status: foundrymodel.FoundryNotWritten},
		"w4": {Status: foundrymodel.FoundryReleaseRefused, Reason: "differs"},
		"w5": {Status: foundrymodel.FoundryReleasePending, Reason: foundrymodel.FoundryReleaseJobFailed},
	}
	// A client that doesn't ask, as a site before 4.16.0, gets none.
	if out, err := s.ListFoundryReviewDecisions(context.Background(), &foundryv1.ListFoundryReviewDecisionsRequest{WorkspaceId: "workspace-a", OntologyId: "o"}); err != nil ||
		len(out.GetDecisions()) != 1 || out.GetDecisions()[0].GetId() != "r1" {
		t.Fatalf("listed %v, %v without asking", out.GetDecisions(), err)
	}
	out, err := s.ListFoundryReviewDecisions(context.Background(), &foundryv1.ListFoundryReviewDecisionsRequest{WorkspaceId: "workspace-a", OntologyId: "o",
		IncludeWithdraws: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range out.GetDecisions() {
		if d.GetId() == "r1" {
			// Removing a release the load may have written takes it back, as
			// the backend's one rule says.
			if d.GetKind() != "release" || !d.GetApplied().GetTakesBack() {
				t.Fatalf("release listed %v", d)
			}
			continue
		}
		if d.GetKind() != "withdraw" || d.GetClaimKey() != key || d.GetStatementHash() != hash || d.GetClaimEnd() != 9 {
			t.Fatalf("listed %v", d)
		}
		got[d.GetId()] = d.GetApplied().GetStatus() + "/" + d.GetApplied().GetReason()
	}
	want := map[string]string{"w1": "pending/", "w2": "withdrawn/", "w3": "not_written/", "w4": "refused/differs", "w5": "unconfirmed/job_failed"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("applied %v", got)
	}
}

// A conflict on a link that holds many values is a property that differs
// from the fact the graph holds, which no approval changes: the answer says
// which conflicts can be approved, and nothing is saved. A version whose
// TOML can't be read says so.
func TestSettleConflictOfManyValuedLink(t *testing.T) {
	review := strings.Replace(heldReview("conflict", testClaimKey), "promised_to", "partner_of", 1)
	s, db, queries := reviewService(t, review)
	_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer),
		settleRequest(releaseChoice(foundrymodel.FoundryStatementHash("partner_of", testStatement))))
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "only a conflict on a link that holds one value can be approved") ||
		len(db.saved) != 0 || len(db.resends) != 0 || len(*queries) != 1 {
		t.Fatalf("err %v, saved %v, resends %v, reads %v", err, db.saved, db.resends, *queries)
	}
	s, db, _ = reviewService(t, heldReview("conflict", testClaimKey))
	db.version.Definition, _ = json.Marshal(engine.Definition{OntologyTOML: "[links.promised_to\n"})
	_, err = s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(releaseChoice(testRead)))
	if status.Code(err) != codes.Internal || len(db.saved) != 0 {
		t.Fatalf("err %v, saved %v", err, db.saved)
	}
}

func TestSettleHeldClaimValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		review string
		choice *foundryv1.FoundryReviewChoice
		code   codes.Code
	}{
		"a resolve of a held claim": {heldReview("low_confidence", testClaimKey), noneChoice(), codes.InvalidArgument},
		"a value of a held claim":   {heldReview("low_confidence", testClaimKey), propChoice(propText("x")), codes.InvalidArgument},
		"no release":                {heldReview("low_confidence", testClaimKey), &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Release{}}, codes.InvalidArgument},
		"no reject":                 {heldReview("low_confidence", testClaimKey), &foundryv1.FoundryReviewChoice{Choice: &foundryv1.FoundryReviewChoice_Reject{}}, codes.InvalidArgument},
		"a reject with no hash":     {heldReview("low_confidence", testClaimKey), rejectChoice(""), codes.FailedPrecondition},
		"no hash":                   {heldReview("low_confidence", testClaimKey), releaseChoice(""), codes.FailedPrecondition},
		"a card read before a load": {heldStatement("low_confidence", testClaimKey, `{"other":"reading"}`), releaseChoice(testRead), codes.FailedPrecondition},
		"another link":              {strings.Replace(heldReview("low_confidence", testClaimKey), "promised_to", "partner_of", 1), releaseChoice(testRead), codes.FailedPrecondition},
		"no statement":              {heldStatement("low_confidence", testClaimKey, ""), releaseChoice(foundrymodel.FoundryStatementHash("promised_to", "")), codes.FailedPrecondition},
		"no link":                   {strings.Replace(heldReview("low_confidence", testClaimKey), `"suggested_link":"promised_to",`, "", 1), releaseChoice(foundrymodel.FoundryStatementHash("", testStatement)), codes.FailedPrecondition},
		"a release of a name":       {`{"items":[{"reason":"unresolved","type":"Customer","doc_id":"a","norm_name":"a"}]}`, releaseChoice(testRead), codes.InvalidArgument},
		"a release of a conflict":   {`{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"name"}]}`, releaseChoice(testRead), codes.InvalidArgument},
		"written before claim keys": {`{"items":[{"reason":"low_confidence","doc_id":"doc-a"}]}`, releaseChoice(testRead), codes.FailedPrecondition},
		"a key the engine refuses":  {heldReview("low_confidence", "ABC"), releaseChoice(testRead), codes.FailedPrecondition},
		"no place":                  {`{"items":[{"reason":"low_confidence","doc_id":"doc-a","claim_key":"` + testClaimKey + `"}]}`, releaseChoice(testRead), codes.FailedPrecondition},
		"a value's hold":            {heldReview("attribute_low_confidence", testClaimKey), releaseChoice(testRead), codes.FailedPrecondition},
		"a release of a held value": {heldValue("currency", `"GBP"`), releaseChoice(testRead), codes.InvalidArgument},
		"a conflict of a link that holds many values": {strings.Replace(heldReview("conflict", testClaimKey), "promised_to", "partner_of", 1),
			releaseChoice(foundrymodel.FoundryStatementHash("partner_of", testStatement)), codes.FailedPrecondition},
		"a reject of a conflict of a link that holds many values": {strings.Replace(heldReview("conflict", testClaimKey), "promised_to", "partner_of", 1),
			rejectChoice(foundrymodel.FoundryStatementHash("partner_of", testStatement)), codes.FailedPrecondition},
		"a conflict of a link the version lacks": {strings.Replace(heldReview("conflict", testClaimKey), "promised_to", "gone", 1),
			releaseChoice(foundrymodel.FoundryStatementHash("gone", testStatement)), codes.FailedPrecondition},
		"a conflict with no link": {strings.Replace(heldReview("conflict", testClaimKey), `"suggested_link":"promised_to",`, "", 1),
			releaseChoice(foundrymodel.FoundryStatementHash("", testStatement)), codes.FailedPrecondition},
		"a constraint's": {heldReview("violation", testClaimKey), releaseChoice(testRead), codes.FailedPrecondition},
		"an identity":    {heldReview("identity", testClaimKey), releaseChoice(testRead), codes.FailedPrecondition},
	} {
		t.Run(name, func(t *testing.T) {
			s, db, _ := reviewService(t, tc.review)
			_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(tc.choice))
			if status.Code(err) != tc.code || len(db.saved) != 0 {
				t.Fatalf("err %v, writes %d", err, len(db.saved))
			}
		})
	}
}

func TestSettleFoundryReviewValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		review string
		choice *foundryv1.FoundryReviewChoice
		code   codes.Code
	}{
		"wrong resolve kind":       {`{"items":[{"reason":"unresolved","type":"Customer","doc_id":"a","norm_name":"variant"}]}`, propChoice(propText("name")), codes.InvalidArgument},
		"wrong prop kind":          {`{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"name"}]}`, noneChoice(), codes.InvalidArgument},
		"unsupported reason":       {`{"items":[{"reason":"unmatched","type":"Customer"}]}`, noneChoice(), codes.InvalidArgument},
		"a 4.9.0 identity review":  {`{"items":[{"reason":"identity","type":"Customer"}]}`, noneChoice(), codes.InvalidArgument},
		"missing review":           {`{"items":[]}`, noneChoice(), codes.NotFound},
		"missing type":             {`{"items":[{"reason":"unresolved"}]}`, noneChoice(), codes.FailedPrecondition},
		"missing name":             {`{"items":[{"reason":"unresolved","type":"Customer","doc_id":"a"}]}`, noneChoice(), codes.FailedPrecondition},
		"empty target":             {`{"items":[{"reason":"unresolved","type":"Customer","doc_id":"a","norm_name":"a"}]}`, resolveChoice(""), codes.InvalidArgument},
		"wrong value type":         {`{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"name"}]}`, propChoice(propNumber(3)), codes.InvalidArgument},
		"removed property":         {`{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"gone"}]}`, propChoice(propNull()), codes.FailedPrecondition},
		"other type":               {`{"items":[{"reason":"unresolved","type":"Other"}]}`, noneChoice(), codes.FailedPrecondition},
		"malformed graph response": {`{`, noneChoice(), codes.Internal},
	} {
		t.Run(name, func(t *testing.T) {
			s, db, _ := reviewService(t, tc.review)
			_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(tc.choice))
			if status.Code(err) != tc.code || len(db.saved) != 0 {
				t.Fatalf("err %v, writes %d", err, len(db.saved))
			}
		})
	}
	for name, change := range map[string]func(*Service, *decisionStore, *foundryv1.SettleFoundryReviewRequest){
		"another workspace": func(_ *Service, _ *decisionStore, r *foundryv1.SettleFoundryReviewRequest) { r.WorkspaceId = "other" },
		"no current load": func(_ *Service, d *decisionStore, _ *foundryv1.SettleFoundryReviewRequest) {
			d.ontology.CurrentLoadID = nil
		},
		"load deleted": func(_ *Service, d *decisionStore, _ *foundryv1.SettleFoundryReviewRequest) { d.load = nil },
		"load writing": func(_ *Service, d *decisionStore, _ *foundryv1.SettleFoundryReviewRequest) {
			d.load.Status = foundrymodel.FoundryLoadWriting
		},
		"missing choice": func(_ *Service, _ *decisionStore, r *foundryv1.SettleFoundryReviewRequest) { r.Decision = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s, db, _ := reviewService(t, `{"items":[]}`)
			r := settleRequest(noneChoice())
			change(s, db, r)
			_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), r)
			if err == nil || len(db.saved) != 0 {
				t.Fatalf("err %v", err)
			}
		})
	}
	t.Run("missing actor", func(t *testing.T) {
		s, db, _ := reviewService(t, `{"items":[]}`)
		_, err := s.SettleFoundryReview(context.Background(), settleRequest(noneChoice()))
		if status.Code(err) != codes.Unauthenticated || len(db.saved) != 0 {
			t.Fatalf("err %v", err)
		}
	})
}

// A prop decision's value is checked as the engine parses it, and stored as
// the engine keeps it: one the engine refuses would fail every later load.
func TestSettleFoundryReviewPropValues(t *testing.T) {
	for _, tc := range []struct {
		prop  string
		value *foundryv1.FoundryPropValue
		saved string // the value stored; empty when refused
	}{
		{"name", propText("  Chosen "), `"Chosen"`},
		{"name", propText(""), ``},
		{"name", propText("   "), ``},
		{"name", propNull(), `null`},
		{"signed", propText("2026-03"), `"2026-03"`},
		{"signed", propText("2026"), `"2026"`},
		{"signed", propText("2026-02-30"), ``},
		{"at", propText("2026-03-14T09:30:00+01:00"), `"2026-03-14T08:30:00Z"`},
		// Kept to the millisecond, as the load stores it; Helix's rendering
		// and a finer fraction save the engine's form of that millisecond.
		{"at", propText("2026-03-14T08:30:00.000Z"), `"2026-03-14T08:30:00Z"`},
		{"at", propText("2026-03-14T08:30:00.250999Z"), `"2026-03-14T08:30:00.250Z"`},
		{"at", propText("2026-03-14T08:30:00.0001Z"), `"2026-03-14T08:30:00Z"`},
		{"at", propText("9999-12-31T23:59:59.9999Z"), `"9999-12-31T23:59:59.999Z"`},
		{"at", propText("9999-12-31T23:30:00-01:00"), ``},
		{"at", propText("2026-03-14"), ``},
		{"count", propNumber(3), `3`},
		{"count", propNumber(3.5), ``},
		{"count", propText("3"), ``},
		// An integer keeps every digit: past 2^53 a double would round it,
		// and int64's extremes are in range.
		{"count", propInteger(9007199254740993), `9007199254740993`},
		{"count", propInteger(math.MaxInt64), `9223372036854775807`},
		{"count", propInteger(math.MinInt64), `-9223372036854775808`},
		{"count", &foundryv1.FoundryPropValue{}, ``},
		// A float keeps what the engine's f64 does.
		{"amount", propInteger(9007199254740993), `9007199254740992`},
		{"amount", propNumber(2.5), `2.5`},
		{"amount", propNumber(math.Inf(1)), ``},
		{"amount", propNumber(math.NaN()), ``},
		{"active", propBoolean(true), `true`},
		{"active", propInteger(1), ``},
	} {
		t.Run(tc.prop+" "+tc.value.String(), func(t *testing.T) {
			s, db, _ := reviewService(t, `{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"`+tc.prop+`"}]}`)
			db.version.Definition, _ = json.Marshal(engine.Definition{OntologyTOML: "[types.Customer]\nkey = [\"id\"]\n" +
				`props = { id = "string", name = "string", signed = "date", at = "datetime", count = "integer", amount = "float", active = "boolean" }`})
			_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(propChoice(tc.value)))
			if tc.saved == "" {
				if status.Code(err) != codes.InvalidArgument || len(db.saved) != 0 {
					t.Fatalf("err %v, saved %v", err, db.saved)
				}
				return
			}
			if err != nil || len(db.saved) != 1 || string(db.saved[0].Value) != tc.saved {
				t.Fatalf("err %v, saved %v", err, db.saved)
			}
		})
	}
}

// A value held back for a person is settled as a value documents dispute is:
// the value read, or another of the property's type, is a decision of the
// property, decided from the review's document, applied to the current load at
// once. Nothing of the review is trusted, and a review that doesn't say whose
// value it is, or what was read, settles nothing.
func TestSettleHeldValue(t *testing.T) {
	toml := "[types.Customer]\nkey = [\"id\"]\n" + `props = { id = "string", currency = "string", seats = "integer" }`
	settle := func(t *testing.T, review string, choice *foundryv1.FoundryReviewChoice) (*foundryv1.FoundryReviewDecisionResponse, *decisionStore, error) {
		t.Helper()
		s, db, queries := reviewService(t, review)
		db.version.Definition, _ = json.Marshal(engine.Definition{OntologyTOML: toml})
		out, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(choice))
		if !strings.Contains((*queries)[0], `"value"`) {
			t.Fatalf("the read leaves out the value held: %s", (*queries)[0])
		}
		return out, db, err
	}
	for name, tc := range map[string]struct {
		review string
		value  *foundryv1.FoundryPropValue
		saved  string
	}{
		"the value read":          {heldValue("currency", `"GBP"`), propText("GBP"), `"GBP"`},
		"another value":           {heldValue("currency", `"GBP"`), propText(" EUR "), `"EUR"`},
		"none":                    {heldValue("currency", `"GBP"`), propNull(), `null`},
		"an integer, every digit": {heldValue("seats", `9007199254740993`), propInteger(9007199254740993), `9007199254740993`},
	} {
		t.Run(name, func(t *testing.T) {
			out, db, err := settle(t, tc.review, propChoice(tc.value))
			if err != nil || len(db.saved) != 1 {
				t.Fatalf("err %v, saved %v", err, db.saved)
			}
			d := db.saved[0]
			if d.Kind != foundrymodel.FoundryReviewProp || d.Type != "Customer" || *d.EntityKey != "customer-1" || string(d.Value) != tc.saved ||
				!reflect.DeepEqual(d.DocumentIDs, []string{"doc-a"}) || d.DocID != nil || d.ClaimKey != nil {
				t.Fatalf("saved %+v", d)
			}
			if len(db.resends) != 1 || out.GetDecision().GetApplied().GetStatus() != "pending" {
				t.Fatalf("resends %v, answered %v", db.resends, out)
			}
		})
	}
	without := func(field string) string {
		var answer struct{ Items []map[string]any }
		if err := json.Unmarshal([]byte(heldValue("currency", `"GBP"`)), &answer); err != nil {
			t.Fatal(err)
		}
		delete(answer.Items[0], field)
		raw, _ := json.Marshal(map[string]any{"items": answer.Items})
		return string(raw)
	}
	for name, tc := range map[string]struct {
		review string
		choice *foundryv1.FoundryReviewChoice
		code   codes.Code
	}{
		"no entity":               {without("entity_key"), propChoice(propText("GBP")), codes.FailedPrecondition},
		"no property":             {without("prop"), propChoice(propText("GBP")), codes.FailedPrecondition},
		"no document":             {without("doc_id"), propChoice(propText("GBP")), codes.FailedPrecondition},
		"no value":                {without("value"), propChoice(propText("GBP")), codes.FailedPrecondition},
		"no claim":                {without("claim_key"), propChoice(propText("GBP")), codes.FailedPrecondition},
		"no place":                {without("start"), propChoice(propText("GBP")), codes.FailedPrecondition},
		"no type":                 {without("type"), propChoice(propText("GBP")), codes.FailedPrecondition},
		"a value of no scalar":    {heldValue("currency", `["GBP"]`), propChoice(propText("GBP")), codes.FailedPrecondition},
		"a value of another type": {heldValue("seats", `"many"`), propChoice(propText("many")), codes.InvalidArgument},
		"a property gone":         {heldValue("plan", `"pro"`), propChoice(propText("pro")), codes.FailedPrecondition},
		"a name's choice":         {heldValue("currency", `"GBP"`), noneChoice(), codes.InvalidArgument},
		"no choice of value":      {heldValue("currency", `"GBP"`), propChoice(&foundryv1.FoundryPropValue{}), codes.InvalidArgument},
	} {
		t.Run(name, func(t *testing.T) {
			if _, db, err := settle(t, tc.review, tc.choice); status.Code(err) != tc.code || len(db.saved) != 0 {
				t.Fatalf("err %v, saved %v", err, db.saved)
			}
		})
	}
	t.Run("an entity the load doesn't hold", func(t *testing.T) {
		review := strings.Replace(heldValue("currency", `"GBP"`), "customer-1", "customer-2", 1)
		if _, db, err := settle(t, review, propChoice(propText("GBP"))); status.Code(err) != codes.InvalidArgument || len(db.saved) != 0 {
			t.Fatalf("err %v, saved %v", err, db.saved)
		}
	})
}

// A held value is rejected by the hash of what was read, as a held claim is:
// the claim, at its place in its document, is saved as rejected, and nothing
// is sent to the load. It is never one of the walk's decisions to re-check,
// nor a label of the claims' precision.
func TestRejectHeldValue(t *testing.T) {
	ctx := ports.WithActor(context.Background(), reviewer)
	read := foundrymodel.FoundryHeldValue{Type: "Customer", EntityKey: "customer-1", Prop: "currency", DocID: "doc-a", ClaimKey: testClaimKey,
		Span: foundrymodel.FoundryClaimSpan{Section: 2, Start: 10, End: 25}}
	for _, drawn := range []string{"", "ranked", "random"} {
		s, db, _ := reviewService(t, heldValue("currency", `"GBP"`))
		req := settleRequest(rejectChoice(read.Hash()))
		req.Drawn = drawn
		out, err := s.SettleFoundryReview(ctx, req)
		if err != nil || len(db.saved) != 1 {
			t.Fatalf("drawn %q: err %v, saved %v", drawn, err, db.saved)
		}
		d := out.GetDecision()
		if d.GetKind() != "reject" || d.GetType() != "" || d.GetDocId() != "doc-a" || d.GetClaimKey() != testClaimKey || d.GetStatementHash() != read.Hash() ||
			d.GetClaimSection() != 2 || d.GetClaimStart() != 10 || d.GetClaimEnd() != 25 || d.Value != nil || d.GetDrawn() != "" {
			t.Fatalf("drawn %q: %v", drawn, d)
		}
		if len(db.resends) != 0 || len(db.labels) != 0 || db.rejectedOn != "load-1" || !reflect.DeepEqual(db.held, []*foundrymodel.FoundryHeldValue{&read}) {
			t.Fatalf("drawn %q: resends %v, labels %v, rejected on %q, held %v", drawn, db.resends, db.labels, db.rejectedOn, db.held)
		}
	}
	// Approving it says which value it settles, so its rejection goes.
	s, db, _ := reviewService(t, heldValue("currency", `"GBP"`))
	db.version.Definition, _ = json.Marshal(engine.Definition{OntologyTOML: "[types.Customer]\nkey = [\"id\"]\n" + `props = { id = "string", currency = "string" }`})
	if _, err := s.SettleFoundryReview(ctx, settleRequest(propChoice(propText("EUR")))); err != nil || !reflect.DeepEqual(db.held, []*foundrymodel.FoundryHeldValue{&read}) {
		t.Fatalf("err %v, held %v", err, db.held)
	}

	for name, tc := range map[string]struct {
		review, hash string
		saveErr      error
		code         codes.Code
		message      string
	}{
		"another entity's reading": {strings.Replace(heldValue("currency", `"GBP"`), "customer-1", "customer-2", 1), read.Hash(), nil,
			codes.FailedPrecondition, "reads differently now"},
		"no hash":              {heldValue("currency", `"GBP"`), "", nil, codes.FailedPrecondition, "reads differently now"},
		"a key no claim has":   {strings.Replace(heldValue("currency", `"GBP"`), testClaimKey, "claim", 1), "", nil, codes.FailedPrecondition, "missing its identity"},
		"no entity":            {strings.Replace(heldValue("currency", `"GBP"`), "customer-1", "", 1), read.Hash(), nil, codes.FailedPrecondition, "missing its identity"},
		"a property decided":   {heldValue("currency", `"GBP"`), read.Hash(), foundrystore.FoundryValueDecided, codes.FailedPrecondition, "remove that decision"},
		"a value to choose of": {`{"items":[{"reason":"prop_conflict","type":"Customer","entity_key":"customer-1","prop":"currency","values":"[]"}]}`, read.Hash(), nil, codes.InvalidArgument, "prop decision"},
	} {
		t.Run(name, func(t *testing.T) {
			s, db, _ := reviewService(t, tc.review)
			db.saveErr = tc.saveErr
			_, err := s.SettleFoundryReview(ctx, settleRequest(rejectChoice(tc.hash)))
			if status.Code(err) != tc.code || !strings.Contains(status.Convert(err).Message(), tc.message) || len(db.saved) != 0 {
				t.Fatalf("err %v, saved %v", err, db.saved)
			}
		})
	}
}

// Held values settle in one batch, a held claim beside them; two of one
// property are one decision, so a batch never sends both.
func TestBatchSettleHeldValues(t *testing.T) {
	value := func(doc, entity, read string) string {
		return `{"reason":"attribute_low_confidence","type":"Customer","entity_key":"` + entity + `","prop":"name","value":"` + read + `","doc_id":"` + doc +
			`","claim_key":"` + testClaimKey + `","section":2,"start":10,"end":25}`
	}
	ctx := ports.WithActor(context.Background(), reviewer)
	reviews := map[string]string{"a": value("doc-a", "customer-1", "Globex"), "b": value("doc-b", "customer-2", "Initech"),
		"same": value("doc-c", "customer-1", "Umbrella"), "claim": heldAt(40)}
	s, db, _ := batchService(t, reviews, "customer-1", "customer-2")
	out, err := s.BatchSettleFoundryReviews(ctx, batchRequest(true, settleItem("a", propChoice(propText("Globex"))),
		settleItem("b", propChoice(propText("Initech Ltd"))), settleItem("claim", releaseChoice(testRead))))
	if err != nil {
		t.Fatal(err)
	}
	if len(db.saved) != 3 || len(db.resends) != 1 || !db.expectOpen {
		t.Fatalf("saved %v, resends %v: %v", db.saved, db.resends, out)
	}
	for i, want := range []string{"Globex", "Initech Ltd"} {
		if got := out.GetResults()[i].GetDecision(); got.GetValue().GetText() != want || got.GetKind() != "prop" || got.GetDrawn() != "ranked" {
			t.Fatalf("result %d: %v", i, out.GetResults()[i])
		}
	}
	s, db, _ = batchService(t, reviews, "customer-1")
	if _, err := s.BatchSettleFoundryReviews(ctx, batchRequest(true, settleItem("a", propChoice(propText("Globex"))),
		settleItem("same", propChoice(propText("Umbrella"))))); status.Code(err) != codes.InvalidArgument || len(db.saved) != 0 {
		t.Fatalf("two of one property: %v, saved %v", err, db.saved)
	}
	// Two held values of one property can both be wrong, and one review is
	// never approved and rejected at once.
	hash := func(doc string) string {
		return foundrymodel.FoundryHeldValue{Type: "Customer", EntityKey: "customer-1", Prop: "name", DocID: doc, ClaimKey: testClaimKey}.Hash()
	}
	s, db, _ = batchService(t, reviews, "customer-1")
	if _, err := s.BatchSettleFoundryReviews(ctx, batchRequest(true, settleItem("a", rejectChoice(hash("doc-a"))),
		settleItem("same", rejectChoice(hash("doc-c"))))); err != nil || len(db.saved) != 2 || len(db.resends) != 0 {
		t.Fatalf("two rejected: %v, saved %v", err, db.saved)
	}
	s, db, _ = batchService(t, reviews, "customer-1")
	if _, err := s.BatchSettleFoundryReviews(ctx, batchRequest(true, settleItem("a", propChoice(propText("Globex"))),
		settleItem("a", rejectChoice(hash("doc-a"))))); status.Code(err) != codes.InvalidArgument || len(db.saved) != 0 {
		t.Fatalf("one review twice: %v, saved %v", err, db.saved)
	}
}

// A stored value is answered with every digit an integer has: listed as a
// double, one past 2^53 would come back as another number.
func TestFoundryReviewDecisionValueReadBack(t *testing.T) {
	for stored, want := range map[string]*foundryv1.FoundryPropValue{
		`9007199254740993`:     propInteger(9007199254740993),
		`9223372036854775807`:  propInteger(math.MaxInt64),
		`-9223372036854775808`: propInteger(math.MinInt64),
		`3`:                    propInteger(3),
		`2.5`:                  propNumber(2.5),
		`1e+20`:                propNumber(1e20),
		`"Chosen"`:             propText("Chosen"),
		`true`:                 propBoolean(true),
		`null`:                 propNull(),
	} {
		d := &foundrymodel.FoundryReviewDecision{ID: "d", Kind: foundrymodel.FoundryReviewProp, Type: "Customer", EntityKey: ptr("customer-1"), Prop: ptr("count"), Value: json.RawMessage(stored)}
		if got := foundryReviewDecisionProto(d).GetValue(); !proto.Equal(got, want) {
			t.Errorf("%s read back as %v, want %v", stored, got, want)
		}
	}
	resolve := &foundrymodel.FoundryReviewDecision{ID: "d", Kind: foundrymodel.FoundryReviewResolve, Type: "Customer", DocID: ptr("doc"), NormName: ptr("name")}
	if got := foundryReviewDecisionProto(resolve).GetValue(); got != nil {
		t.Errorf("a resolve has no value, got %v", got)
	}
}

func TestListDeleteFoundryReviewDecisions(t *testing.T) {
	s, db, _ := reviewService(t, `{}`)
	for i := 0; i < 101; i++ {
		db.rows = append(db.rows, &foundrymodel.FoundryReviewDecision{ID: "d", Kind: foundrymodel.FoundryReviewResolve, Type: "Customer"})
	}
	out, err := s.ListFoundryReviewDecisions(context.Background(), &foundryv1.ListFoundryReviewDecisionsRequest{WorkspaceId: "workspace-a", OntologyId: "o"})
	if err != nil || len(out.GetDecisions()) != 100 || out.GetNextPageToken() != "d" {
		t.Fatalf("%v %v", out, err)
	}
	for _, ws := range []string{"workspace-a", "other"} {
		_, err := s.DeleteFoundryReviewDecision(context.Background(), &foundryv1.DeleteFoundryReviewDecisionRequest{WorkspaceId: ws, OntologyId: "o", Id: "d"})
		if ws == "workspace-a" && (err != nil || db.deleted != "d") {
			t.Fatal(err)
		}
		if ws == "other" && status.Code(err) != codes.NotFound {
			t.Fatal(err)
		}
		_, err = s.ListFoundryReviewDecisions(context.Background(), &foundryv1.ListFoundryReviewDecisionsRequest{WorkspaceId: ws, OntologyId: "o"})
		if ws == "other" && status.Code(err) != codes.NotFound {
			t.Fatal(err)
		}
	}
	_, err = s.DeleteFoundryReviewDecision(context.Background(), &foundryv1.DeleteFoundryReviewDecisionRequest{WorkspaceId: "workspace-a", OntologyId: "o", Id: "missing"})
	if status.Code(err) != codes.NotFound {
		t.Fatal(err)
	}
	// A removal hands the store the resend job that withdraws a value
	// decision from the current load, asked for by who removed it.
	_, err = s.DeleteFoundryReviewDecision(ports.WithActor(context.Background(), reviewer),
		&foundryv1.DeleteFoundryReviewDecisionRequest{WorkspaceId: "workspace-a", OntologyId: "o", Id: "v"})
	if err != nil || db.deleted != "v" {
		t.Fatal(err)
	}
	if last := db.resends[len(db.resends)-1]; last.ID == "" || last.RequestedByUserID == nil || *last.RequestedByUserID != reviewer.UserID {
		t.Fatalf("resend %+v", last)
	}
}

func TestSettleFoundryReviewReadFailures(t *testing.T) {
	review := `{"items":[{"reason":"unresolved","type":"Customer","doc_id":"doc-a","norm_name":"variant"}]}`
	for _, code := range []int{429, 500} {
		s, db, _ := reviewService(t, review)
		s.deps.Graph = graphFunc(func(context.Context, string, []byte) (int, []byte, error) { return code, []byte(`{}`), nil })
		_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(noneChoice()))
		if status.Code(err) != codes.Unavailable || len(db.saved) != 0 {
			t.Fatalf("%v", err)
		}
	}
	s, db, _ := reviewService(t, review)
	calls := 0
	s.deps.Graph = graphFunc(func(context.Context, string, []byte) (int, []byte, error) {
		calls++
		body := keyed(review)
		if calls > 1 {
			body = `{"items":[]}`
		}
		return 200, []byte(body), nil
	})
	_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(resolveChoice("other-load-entity")))
	if status.Code(err) != codes.InvalidArgument || len(db.saved) != 0 {
		t.Fatalf("%v", err)
	}
	for _, saveErr := range []error{foundrystore.ErrConflict, foundrystore.ErrNotFound, io.ErrUnexpectedEOF} {
		s, db, _ := reviewService(t, review)
		db.saveErr = saveErr
		_, err := s.SettleFoundryReview(ports.WithActor(context.Background(), reviewer), settleRequest(noneChoice()))
		want := codes.Internal
		if saveErr == foundrystore.ErrConflict {
			want = codes.FailedPrecondition
		}
		if saveErr == foundrystore.ErrNotFound {
			want = codes.NotFound
		}
		if status.Code(err) != want || len(db.saved) != 0 {
			t.Fatalf("%v", err)
		}
	}
}
