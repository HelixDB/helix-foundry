package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/ontology/reviewcards"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// heldTier is the tier of customer a document's n-th claim states, which the
// load held back for a person.
func heldTier(doc, customer string, n int) *model.FoundryHeldValue {
	return &model.FoundryHeldValue{Type: "Customer", EntityKey: customer, Prop: "tier", DocID: doc, ClaimKey: strings.Repeat("ef", 32),
		Span: model.FoundryClaimSpan{Section: uint32(n), Start: 4, End: 20}}
}

// chosen settles h with tier, as user; refusedValue says h is wrong.
func (f resendFixture) chosen(h *model.FoundryHeldValue, tag, user, tier string) *model.FoundrySettle {
	return &model.FoundrySettle{D: by(f.value(tag, h.EntityKey, tier), tag, user), Held: h}
}

func (f resendFixture) refusedValue(h *model.FoundryHeldValue, tag, user string) *model.FoundrySettle {
	hash, span := h.Hash(), h.Span
	return &model.FoundrySettle{Held: h, D: &model.FoundryReviewDecision{ID: id26(tag), OntologyID: f.ontology.ID, Kind: model.FoundryReviewReject,
		DocID: &h.DocID, ClaimKey: &h.ClaimKey, ClaimSpan: &span, StatementHash: &hash, DecidedByUserID: id26(user)}}
}

// A held value's item is of the value its review held back: its property's
// decision, or a rejection of that claim as read.
func TestFoundrySettleValidateHeldValue(t *testing.T) {
	f := newResendFixture(t, "HVAL")
	h := heldTier(f.a, "acme", 0)
	assert.NoError(t, f.chosen(h, "1", "ada", "gold").Validate())
	assert.NoError(t, f.refusedValue(h, "2", "ada").Validate())
	another := f.refusedValue(h, "3", "ada")
	another.Held = heldTier(f.a, "globex", 0)
	elsewhere := f.refusedValue(h, "4", "ada")
	elsewhere.Held = heldTier(f.b, "acme", 0)
	for name, it := range map[string]*model.FoundrySettle{
		"another entity's value":     {D: f.value("5", "globex", "gold"), Held: h},
		"another entity's rejection": another,
		"another place's rejection":  elsewhere,
		"an approved claim":          {D: f.held(f.a, 0, readA), Held: h},
		"a name":                     {D: f.resolveOf("6", f.a, "acme", nil), Name: model.FoundryNameLinked{}, Held: h},
	} {
		assert.Error(t, it.Validate(), name)
	}
}

// Rejecting a held value is saved and goes nowhere: no load's list takes it
// and no job is queued. Approving the value later takes the rejection's
// place, so taking that back asks again; the property's decision made from
// another card leaves it.
func TestFoundryRejectHeldValue(t *testing.T) {
	f := newResendFixture(t, "HREJ")
	h, other := heldTier(f.a, "acme", 0), heldTier(f.b, "acme", 1)
	no := f.refusedValue(h, "HREJ-no", "ada")
	refusals, queued := f.batch(t, "1", f.load, true, no, f.refusedValue(other, "HREJ-other", "ada"))
	assert.Equal(t, []*model.FoundrySettleRefusal{nil, nil}, refusals)
	assert.False(t, queued)
	assert.Zero(t, f.resends(t))
	var copies int
	require.NoError(t, testDB.QueryRow(`SELECT COUNT(*) FROM foundry_load_decisions WHERE load_id=?`, f.load).Scan(&copies))
	assert.Zero(t, copies)

	yes := f.chosen(h, "HREJ-yes", "ada", "gold")
	refusals, queued = f.batch(t, "2", f.load, true, yes)
	assert.Equal(t, []*model.FoundrySettleRefusal{nil}, refusals)
	assert.True(t, queued)
	assert.Equal(t, map[string]model.FoundryReviewDecisionKind{yes.D.ID: model.FoundryReviewProp, id26("HREJ-other"): model.FoundryReviewReject}, f.kinds(t))
}

// A property a saved decision sets isn't rejected, whoever decided it: the
// value stands in the load, and only removing the decision takes it back.
// The rest of the batch goes on.
func TestFoundryRejectHeldValueDecided(t *testing.T) {
	ctx := context.Background()
	f := newResendFixture(t, "HDEC")
	h, free := heldTier(f.a, "acme", 0), heldTier(f.a, "globex", 1)
	yes := f.chosen(h, "HDEC-yes", "ada", "gold")
	refusals, _ := f.batch(t, "1", f.load, true, yes)
	require.Equal(t, []*model.FoundrySettleRefusal{nil}, refusals)

	refusals, _ = f.batch(t, "2", f.load, false, f.refusedValue(h, "HDEC-no", "ada"), f.refusedValue(free, "HDEC-free", "ada"))
	require.NotNil(t, refusals[0])
	assert.Equal(t, model.FoundrySettleInvalid, refusals[0].Reason)
	assert.ErrorIs(t, refusals[0].Err, store.FoundryValueDecided)
	assert.Nil(t, refusals[1])
	assert.Equal(t, map[string]model.FoundryReviewDecisionKind{yes.D.ID: model.FoundryReviewProp, id26("HDEC-free"): model.FoundryReviewReject}, f.kinds(t))

	// Removed, it can be rejected.
	require.NoError(t, f.db.DeleteFoundryReviewDecision(ctx, f.ontology.WorkspaceID, f.ontology.ID, yes.D.ID, resendJob("HDEC-3")))
	refusals, _ = f.batch(t, "4", f.load, true, f.refusedValue(h, "HDEC-no", "ada"))
	assert.Nil(t, refusals[0])
}

// Expecting its card open, a held value another person rejected, or whose
// property they decided, is refused with their decision, never replaced; a
// rejection of another claim, or of the same claim read as another entity's,
// decides nothing here.
func TestFoundrySettleHeldValueExpectOpen(t *testing.T) {
	f := newResendFixture(t, "HOPEN")
	h, other := heldTier(f.a, "acme", 0), heldTier(f.a, "globex", 1)
	no, yes := f.refusedValue(h, "HOPEN-no", "ada"), f.chosen(other, "HOPEN-yes", "ada", "gold")
	refusals, _ := f.batch(t, "ada", f.load, true, no, yes)
	require.Equal(t, []*model.FoundrySettleRefusal{nil, nil}, refusals)

	refusals, queued := f.batch(t, "alan", f.load, true, f.chosen(h, "HOPEN-1", "alan", "gold"), f.refusedValue(h, "HOPEN-2", "alan"),
		f.chosen(other, "HOPEN-3", "alan", "silver"), f.refusedValue(other, "HOPEN-4", "alan"))
	for i, want := range []*model.FoundrySettle{no, no, yes, yes} {
		require.NotNil(t, refusals[i], i)
		assert.Equal(t, model.FoundrySettleDecided, refusals[i].Reason, i)
		require.NotNil(t, refusals[i].Decided, i)
		assert.Equal(t, want.D.ID, refusals[i].Decided.ID, i)
	}
	assert.False(t, queued)

	refusals, _ = f.batch(t, "alan-2", f.load, true, f.refusedValue(heldTier(f.b, "acme", 0), "HOPEN-5", "alan"),
		f.chosen(heldTier(f.a, "initech", 0), "HOPEN-6", "alan", "gold"))
	assert.Equal(t, []*model.FoundrySettleRefusal{nil, nil}, refusals)
}

// A held value's card closes with a rejection of what it reads, in this load
// and in a later one, and opens again once that is removed. A rejection of
// the claim as another entity's leaves it open, as a decision of the property
// closes it.
func TestFoundryReviewCardOpenHeldValue(t *testing.T) {
	ctx := context.Background()
	f := newCardsFixture(t, "rhv")
	f.reviews = func(doc, tag string) []*reviewcards.Review {
		h := heldTier(doc, "acme", 0)
		section, start, end := int64(h.Span.Section), int64(h.Span.Start), int64(h.Span.End)
		return []*reviewcards.Review{{Key: tag + "-held", Reason: "attribute_low_confidence", DocID: doc, Type: h.Type, EntityKey: h.EntityKey,
			Prop: h.Prop, Value: json.RawMessage(`"gold"`), ClaimKey: h.ClaimKey, Section: &section, Start: &start, End: &end,
			Concerned: []reviewcards.Entity{{Type: h.Type, Key: h.EntityKey}}}}
	}
	f.pass(t)
	open := func() []string { return keys(f.list(t, model.FoundryReviewCardFilter{})) }
	a, b := f.a[3:5]+"-held", f.b[3:5]+"-held"
	require.ElementsMatch(t, []string{a, b}, open())
	card := f.list(t, model.FoundryReviewCardFilter{DocumentID: f.a})[0]
	require.NotNil(t, card.StatementHash)
	assert.Equal(t, heldTier(f.a, "acme", 0).Hash(), *card.StatementHash, "the index hashes a held value as a rejection of it does")

	f.batch(t, "1", f.load, true, f.refusedValue(heldTier(f.a, "globex", 0), "rhv-1", "ada"))
	assert.Len(t, open(), 2, "read as another entity's")
	no := f.refusedValue(heldTier(f.a, "acme", 0), "rhv-2", "ada")
	f.batch(t, "2", f.load, true, no)
	assert.Equal(t, []string{b}, open())
	_, isOpen, err := f.db.GetFoundryReviewCard(ctx, f.load, card.ID)
	require.NoError(t, err)
	assert.False(t, isOpen)
	_, err = f.db.RecountFoundryReviewLoads(ctx, 10)
	require.NoError(t, err)
	summaries, err := f.db.ListFoundryReviewSummaries(ctx, f.ontology.WorkspaceID)
	require.NoError(t, err)
	assert.Equal(t, 1, summaries.Ontologies[0].Open)

	// A later load reads the same claim: its card is closed as it is made.
	_, err = testDB.Exec(`INSERT INTO foundry_review_cards (load_id, card_id, ontology_id, kind, lane, kind_order, doc_id, type, entity_key, prop,
 claim_section, claim_start, claim_end, statement_hash, review_key, review_keys, review_count, blocked, facts, per_decision, shuffle)
SELECT ?, card_id, ontology_id, kind, lane, kind_order, doc_id, type, entity_key, prop, claim_section, claim_start, claim_end, statement_hash,
 review_key, review_keys, review_count, blocked, facts, per_decision, shuffle FROM foundry_review_cards WHERE load_id=?`, id26("rhv-later"), f.load)
	require.NoError(t, err)
	_, isOpen, err = f.db.GetFoundryReviewCard(ctx, id26("rhv-later"), card.ID)
	require.NoError(t, err)
	assert.False(t, isOpen)

	require.NoError(t, f.db.DeleteFoundryReviewDecision(ctx, f.ontology.WorkspaceID, f.ontology.ID, no.D.ID, resendJob("rhv-3")))
	assert.ElementsMatch(t, []string{a, b}, open())
	f.batch(t, "4", f.load, true, f.chosen(heldTier(f.a, "acme", 0), "rhv-4", "ada", "gold"))
	assert.Empty(t, open(), "the property's decision settles every held value of it")
}
