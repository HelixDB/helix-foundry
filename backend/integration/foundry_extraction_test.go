package integration

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
)

// Every code a failed extraction carries says what it means in a sentence; too_large names every
// limit that records it, the engine's and the decision caps, and that splitting helps, since the
// load records only the code. A code this build doesn't know, or none, says nothing.
func TestExtractionErrorMessageSaysEveryCode(t *testing.T) {
	tooLarge := extractionErrorMessage("too_large", nil)
	for code, want := range map[foundrymodel.FoundryExtractionErrorCode]string{
		foundrymodel.FoundryExtractionTooLarge:    tooLarge,
		foundrymodel.FoundryExtractionUnsupported: "Ontologies don't read its format, or its text couldn't be read.",
		foundrymodel.FoundryExtractionModel:       "The model couldn't read it.",
		foundrymodel.FoundryExtractionStore:       "The database couldn't store what was read.",
	} {
		assert.Equal(t, want, extractionErrorMessage(string(code), nil), code)
	}
	assert.Len(t, extractionErrorMessages, 4, "a new code gets its sentence")
	for _, says := range []string{
		"the load went on without it and won't retry it",
		"its text is past what one read takes",
		"its sections or what the model read from it are more than one write stores",
		fmt.Sprintf("more than %d decisions people made of one kind (%d in all)",
			foundrymodel.FoundryExtractKindDecisionsMax, foundrymodel.FoundryExtractAllDecisionsMax),
		"which depends on the load",
		"Splitting it into smaller documents helps with each.",
	} {
		assert.Contains(t, tooLarge, says)
	}
	assert.Empty(t, extractionErrorMessage("", nil))
	assert.Empty(t, extractionErrorMessage("newer", nil))
}

// A PDF whose read failed is recorded with the read's code, and its read says why, as the site
// shows it; any other failure of a PDF, or one whose text was read, is any document's.
func TestExtractionErrorMessageOfAPDFIsItsReads(t *testing.T) {
	pdf := func(state foundryv1.FoundryFileReadState, message string) *foundryv1.FoundryFileRead {
		read := &foundryv1.FoundryFileRead{Kind: foundryv1.FoundryReadKind_FOUNDRY_READ_KIND_PDF, State: state}
		if message != "" {
			read.Error = &foundryv1.FoundryFileReadError{Code: "unsupported", Message: message}
		}
		return read
	}
	failed := pdf(foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_FAILED, "Scanned PDF: no text to read")
	assert.Equal(t, "Scanned PDF: no text to read", extractionErrorMessage("unsupported", failed))
	assert.Equal(t, "Scanned PDF: no text to read", extractionErrorMessage("too_large", failed))
	assert.Equal(t, "Its text couldn't be read; read.error_code says why.",
		extractionErrorMessage("too_large", pdf(foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_FAILED, "")))
	assert.Equal(t, "The model couldn't read it.", extractionErrorMessage("model", failed))
	assert.Equal(t, extractionErrorMessages[foundrymodel.FoundryExtractionTooLarge],
		extractionErrorMessage("too_large", pdf(foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READY, "")))
	// Only a PDF's read is one a load records.
	table := &foundryv1.FoundryFileRead{Kind: foundryv1.FoundryReadKind_FOUNDRY_READ_KIND_TABLE, State: foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_FAILED,
		Error: &foundryv1.FoundryFileReadError{Code: "too_large", Message: "its rows come to more than 64 MiB as JSON"}}
	assert.Equal(t, extractionErrorMessages[foundrymodel.FoundryExtractionTooLarge], extractionErrorMessage("too_large", table))
}

// extractionsBackend lists the ontology's documents.
type extractionsBackend struct {
	foundryv1.FoundryServiceClient
	documents []*foundryv1.FoundryDocument
}

func (b *extractionsBackend) ListFoundryOntologyDocuments(context.Context, *foundryv1.ListFoundryOntologyDocumentsRequest, ...grpc.CallOption) (*foundryv1.ListFoundryDocumentsResponse, error) {
	return &foundryv1.ListFoundryDocumentsResponse{Documents: b.documents}, nil
}

// A caller of list_documents reads why a document failed beside its code, through the tool's
// output schema, which says what too_large covers; a document that didn't fail carries none.
func TestListDocumentsSaysWhyADocumentFailed(t *testing.T) {
	b := &extractionsBackend{documents: []*foundryv1.FoundryDocument{
		{Id: "doc-1", Status: "uploaded", Extraction: &foundryv1.FoundryDocumentExtraction{
			Status: "failed", Error: &foundryv1.FoundryExtractionError{Code: "too_large"},
		}},
		{Id: "doc-2", Status: "uploaded", Extraction: &foundryv1.FoundryDocumentExtraction{
			Status: "failed", Error: &foundryv1.FoundryExtractionError{Code: "store", Retryable: true},
		}},
		{Id: "doc-3", Status: "uploaded", Extraction: &foundryv1.FoundryDocumentExtraction{Status: "extracted"}},
	}}
	out := called(t, &Service{Foundry: b}, toolFoundryListDocuments, map[string]any{"workspace_id": "workspace-1", "ontology_id": "ontology-1"})
	documents := out["documents"].([]any)
	require.Len(t, documents, 3)
	extraction := func(i int) map[string]any { return documents[i].(map[string]any)["extraction"].(map[string]any) }
	assert.Equal(t, "too_large", extraction(0)["error_code"])
	assert.Equal(t, extractionErrorMessages[foundrymodel.FoundryExtractionTooLarge], extraction(0)["error_message"])
	assert.NotContains(t, extraction(0), "retryable")
	assert.Equal(t, "The database couldn't store what was read.", extraction(1)["error_message"])
	assert.Equal(t, true, extraction(1)["retryable"])
	assert.NotContains(t, extraction(2), "error_code")
	assert.NotContains(t, extraction(2), "error_message")

	tools, err := connect(t, &Service{}, reader()).ListTools(context.Background(), nil)
	require.NoError(t, err)
	found := false
	for _, tool := range tools.Tools {
		if tool.Name != toolFoundryListDocuments {
			continue
		}
		found = true
		schema := mustJSON(t, tool.OutputSchema)
		for _, says := range []string{
			`"error_message"`, "its text is past what one read takes", "or what the model read from it, are more than one write stores",
			fmt.Sprintf("more than %d decisions people made of one kind, or %d in all", foundrymodel.FoundryExtractKindDecisionsMax, foundrymodel.FoundryExtractAllDecisionsMax),
			"so it depends on the load", "splitting the document into smaller documents helps with each limit", "Which limit it passed is not recorded",
			"a document a load found too large says so in extraction.error_code",
		} {
			assert.Contains(t, schema, says)
		}
	}
	assert.True(t, found, "list_documents is a reader's tool")
}
