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

// failure is a failed extraction's error: a code, whether a load retries it, and the model's class.
func failure(code string, retryable bool, modelFailure string) *foundryv1.FoundryExtractionError {
	return &foundryv1.FoundryExtractionError{Code: code, Retryable: retryable, ModelFailure: modelFailure}
}

// Every code a failed extraction carries says what it means in a sentence; too_large names every
// limit that records it, the engine's and the decision caps, and that splitting helps, since the
// load records only the code. A code this build doesn't know, or none, says nothing.
func TestExtractionErrorMessageSaysEveryCode(t *testing.T) {
	text := &foundryv1.FoundryDocument{Id: "d", Status: "uploaded", MediaType: "text/markdown"}
	tooLarge := extractionErrorMessage(failure("too_large", false, ""), text)
	for code, want := range map[foundrymodel.FoundryExtractionErrorCode]string{
		foundrymodel.FoundryExtractionTooLarge:    tooLarge,
		foundrymodel.FoundryExtractionUnsupported: "Ontologies don't read its format, or its text couldn't be read.",
		foundrymodel.FoundryExtractionModel:       "The model couldn't read it.",
		foundrymodel.FoundryExtractionStore:       "The database couldn't store what was read.",
	} {
		assert.Equal(t, want, extractionErrorMessage(failure(string(code), false, ""), text), code)
		assert.Equal(t, want, extractionErrorMessage(failure(string(code), false, ""), nil), code)
	}
	assert.Len(t, extractionErrorMessages, 4, "a new code gets its sentence")
	for _, says := range []string{
		"It is more than a load takes in one document",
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
	assert.Empty(t, extractionErrorMessage(nil, text))
	assert.Empty(t, extractionErrorMessage(failure("", true, ""), text))
	assert.Empty(t, extractionErrorMessage(failure("newer", true, ""), text), "nothing to say a retry of")
	// A retry of any other code is the next load's.
	assert.Equal(t, "The database couldn't store what was read. The next load tries again.",
		extractionErrorMessage(failure("store", true, ""), text))
}

// A model failure says the class the model failed with, as the site does, and whether Helix reads
// it again on its own (the provider's quota, account or business, or a class not kept) or the next
// load does.
func TestExtractionErrorMessageOfTheModelSaysItsClass(t *testing.T) {
	for _, c := range []struct{ class, want string }{
		{"quota", "The model provider's quota or credit ran out, so the model couldn't read it. Helix tries again on its own."},
		{"auth", "The model provider refused the account or its model, so the model couldn't read it. Helix tries again on its own."},
		{"not_found", "The model provider refused the account or its model, so the model couldn't read it. Helix tries again on its own."},
		{"rate_limited", "The model provider was busy, so the model couldn't read it. Helix tries again on its own."},
		{"timeout", "The model provider was busy, so the model couldn't read it. Helix tries again on its own."},
		{"context_too_long", "It was too long for the model to read. The next load tries again."},
		{"truncated", "It was too long for the model to read. The next load tries again."},
		{"refused", "The model couldn't read it. The next load tries again."},
		{"malformed", "The model couldn't read it. The next load tries again."},
		{"", "The model couldn't read it. Helix tries again on its own."},
	} {
		assert.Equal(t, c.want, extractionErrorMessage(failure("model", true, c.class), nil), c.class)
	}
	assert.Equal(t, "The model provider was busy, so the model couldn't read it.",
		extractionErrorMessage(failure("model", false, "unavailable"), nil), "a failure no load retries says no retry")
}

// A PDF a load failed with its read's code is its read's, as the site shows it: why its read
// failed, that the next load reads the text an older load skipped, or that its text couldn't be
// read; any other failure of a PDF, or one whose text was read and that a load found too large,
// is any document's.
func TestExtractionErrorMessageOfAPDFIsItsReads(t *testing.T) {
	pdf := func(state foundryv1.FoundryFileReadState, message string) *foundryv1.FoundryDocument {
		read := &foundryv1.FoundryFileRead{Kind: foundryv1.FoundryReadKind_FOUNDRY_READ_KIND_PDF, State: state}
		if message != "" {
			read.Error = &foundryv1.FoundryFileReadError{Code: "unsupported", Message: message}
		}
		return &foundryv1.FoundryDocument{Id: "d", Status: "uploaded", MediaType: "application/pdf", Read: read}
	}
	failed := pdf(foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_FAILED, "Scanned PDF: no text to read")
	ready := pdf(foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READY, "")
	reading := pdf(foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READING, "")
	tooLarge := extractionErrorMessages[foundrymodel.FoundryExtractionTooLarge]
	for _, c := range []struct {
		name, code string
		doc        *foundryv1.FoundryDocument
		want       string
	}{
		{"failed read, unsupported", "unsupported", failed, "Scanned PDF: no text to read"},
		{"failed read, too_large", "too_large", failed, "Scanned PDF: no text to read"},
		{"failed read with no message", "too_large", pdf(foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_FAILED, ""),
			"Its text couldn't be read; read.error_code says why."},
		{"read since an older load skipped it", "unsupported", ready, "Its text wasn't read when this load ran. The next load reads it."},
		{"read, then found too large", "too_large", ready, tooLarge},
		{"still reading, unsupported", "unsupported", reading, "Foundry couldn't read its text."},
		{"still reading, too_large", "too_large", reading, "Foundry couldn't read its text."},
		{"no read, told by its type", "unsupported", &foundryv1.FoundryDocument{Id: "d", Status: "uploaded", MediaType: "application/pdf"},
			"Foundry couldn't read its text."},
		{"deleted, so no read to speak of", "unsupported",
			&foundryv1.FoundryDocument{Id: "d", Status: "deleted", MediaType: "application/pdf", Read: ready.Read},
			"Foundry couldn't read its text."},
		{"the model's failure", "model", failed, "The model couldn't read it."},
	} {
		assert.Equal(t, c.want, extractionErrorMessage(failure(c.code, false, ""), c.doc), c.name)
	}
	// Only a PDF's read is one a load records.
	table := &foundryv1.FoundryDocument{Id: "d", Status: "uploaded", MediaType: "text/csv", Read: &foundryv1.FoundryFileRead{
		Kind: foundryv1.FoundryReadKind_FOUNDRY_READ_KIND_TABLE, State: foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_FAILED,
		Error: &foundryv1.FoundryFileReadError{Code: "too_large", Message: "its rows come to more than 64 MiB as JSON"},
	}}
	assert.Equal(t, tooLarge, extractionErrorMessage(failure("too_large", false, ""), table))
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
	assert.Equal(t, "The database couldn't store what was read. The next load tries again.", extraction(1)["error_message"])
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
			"too_large is more than a load takes in one document", "whether Helix or the next load reads it again",
		} {
			assert.Contains(t, schema, says)
		}
	}
	assert.True(t, found, "list_documents is a reader's tool")
}
