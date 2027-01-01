package integration

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// A document's extraction says what the load did with each decision on a
// name that met it, and how many entities a carried name linked (4.22.0).
func TestFoundryDocumentNames(t *testing.T) {
	id, reason := "dec-1", "two_rows"
	out := (&Service{}).FoundryDocument(&foundryv1.FoundryDocument{Id: "doc-1", Extraction: &foundryv1.FoundryDocumentExtraction{
		Status: "extracted", ResolvedCarried: 3,
		Names: []*foundryv1.FoundryDocumentName{
			{Decision: "resolve", Type: "Customer", NormName: "acme", DecisionId: &id, Outcome: "written"},
			{Decision: "alias", Type: "Customer", NormName: "helio", Outcome: "refused", Reason: &reason},
		},
	}})
	assert.Equal(t, int32(3), out.Extraction.Carried)
	assert.Equal(t, []FoundryExtractionNameOutput{
		{Decision: "resolve", Type: "Customer", NormName: "acme", DecisionID: "dec-1", Outcome: "written"},
		{Decision: "alias", Type: "Customer", NormName: "helio", Outcome: "refused", Reason: "two_rows"},
	}, out.Extraction.Names)
	// None said, none listed.
	assert.Nil(t, (&Service{}).FoundryDocument(&foundryv1.FoundryDocument{Id: "doc-2", Extraction: &foundryv1.FoundryDocumentExtraction{Status: "extracted"}}).Extraction.Names)
}

// A document's extraction says where its values went beside those written:
// held back for a person, opening a conflict, left out for room, and the
// entities it created. None of them, none said.
func TestFoundryDocumentValueCounts(t *testing.T) {
	out := (&Service{}).FoundryDocument(&foundryv1.FoundryDocument{Id: "doc-1", Extraction: &foundryv1.FoundryDocumentExtraction{
		Status: "extracted", Attributes: 1, AttributeReviews: 2, PropConflicts: 1, Created: 3, AttributesOverEntries: 4,
	}})
	x := out.Extraction
	assert.Equal(t, int32(1), x.Values)
	assert.Equal(t, int32(2), x.ValuesHeldBack)
	assert.Equal(t, int32(1), x.ValueConflicts)
	assert.Equal(t, int32(3), x.EntitiesCreated)
	assert.Equal(t, int32(4), x.ValuesLeftOut)
	raw, err := json.Marshal(x)
	assert.NoError(t, err)
	var said map[string]any
	assert.NoError(t, json.Unmarshal(raw, &said))
	for field, want := range map[string]float64{"values": 1, "values_held_back": 2, "value_conflicts": 1, "entities_created": 3, "values_left_out": 4} {
		assert.Equal(t, want, said[field], field)
	}

	raw, err = json.Marshal((&Service{}).FoundryDocument(&foundryv1.FoundryDocument{Id: "doc-2", Extraction: &foundryv1.FoundryDocumentExtraction{Status: "extracted"}}).Extraction)
	assert.NoError(t, err)
	said = nil
	assert.NoError(t, json.Unmarshal(raw, &said))
	assert.Contains(t, said, "values", "values is always said")
	for _, field := range []string{"values_held_back", "value_conflicts", "entities_created", "values_left_out"} {
		assert.NotContains(t, said, field)
	}
}
