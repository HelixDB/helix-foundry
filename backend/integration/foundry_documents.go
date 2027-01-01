package integration

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// ListFoundryDocuments lists what the ontology reads, or one document set of the Workspace. Each
// passes the check of the call it makes. A set is the Workspace's, as on the website, for a user;
// a key's grant is on the ontology's project, so it reaches only a set that ontology reads.
func (s *Service) ListFoundryDocuments(
	ctx context.Context, identity *Identity, call *Call, input ListFoundryDocumentsInput,
) (ListFoundryDocumentsOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID}, input.SetID) || len(input.PageToken) > 1024 {
		return ListFoundryDocumentsOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.ListFoundryOntologyDocumentsRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, PageToken: input.PageToken}
	methods := []string{"ListFoundryOntologyDocuments"}
	if input.SetID != "" {
		methods = []string{"ListFoundryOntologyDocuments", "ListFoundryDocuments", "ListFoundryDocumentSets"}
	}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead, methods...); err != nil {
		return ListFoundryDocumentsOutput{}, 0, err
	}
	var response *foundryv1.ListFoundryDocumentsResponse
	var err error
	if input.SetID == "" {
		response, err = s.Foundry.ListFoundryOntologyDocuments(ctx, req)
	} else {
		if identity.ServiceKey {
			if err := s.requireSetReadBy(ctx, input.WorkspaceID, input.SetID, input.OntologyID); err != nil {
				return ListFoundryDocumentsOutput{}, 0, err
			}
		}
		response, err = s.Foundry.ListFoundryDocuments(ctx, &foundryv1.ListFoundryDocumentsRequest{
			WorkspaceId: input.WorkspaceID, SetId: input.SetID, PageToken: input.PageToken,
		})
	}
	if err != nil {
		return ListFoundryDocumentsOutput{}, 0, FoundryError(err)
	}
	out := ListFoundryDocumentsOutput{
		ContentTrust: contentTrustUntrusted, NextPage: response.GetNextPageToken(), Documents: make([]FoundryDocumentOutput, 0, len(response.GetDocuments())),
	}
	for _, doc := range response.GetDocuments() {
		out.Documents = append(out.Documents, s.FoundryDocument(doc))
	}
	return out, len(out.Documents), nil
}

// GetFoundryDocumentText reads one document of the ontology with its text. A grantee reads one
// that a load its grants cover holds, as the backend checks; a key's grant is on the ontology's
// project, so it reaches only a document of a set that ontology reads.
func (s *Service) GetFoundryDocumentText(
	ctx context.Context, identity *Identity, call *Call, input GetFoundryDocumentTextInput,
) (GetFoundryDocumentTextOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.DocumentID}) {
		return GetFoundryDocumentTextOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.GetFoundryOntologyDocumentRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: input.DocumentID}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"GetFoundryOntologyDocument", "GetFoundryDocumentContent"); err != nil {
		return GetFoundryDocumentTextOutput{}, 0, err
	}
	doc, err := s.Foundry.GetFoundryOntologyDocument(ctx, req)
	if err != nil {
		return GetFoundryDocumentTextOutput{}, 0, FoundryError(err)
	}
	if identity.ServiceKey && (identity.IsGrantee == nil || !identity.IsGrantee(ctx)) {
		if err := s.requireSetReadBy(ctx, input.WorkspaceID, doc.GetDocument().GetSetId(), input.OntologyID); err != nil {
			return GetFoundryDocumentTextOutput{}, 0, err
		}
	}
	content, err := s.Foundry.GetFoundryDocumentContent(ctx, &foundryv1.GetFoundryDocumentContentRequest{WorkspaceId: input.WorkspaceID, Id: input.DocumentID})
	if err != nil {
		return GetFoundryDocumentTextOutput{}, 0, FoundryError(err)
	}
	return GetFoundryDocumentTextOutput{
		ContentTrust: contentTrustUntrusted, Document: s.FoundryDocument(doc.GetDocument()), Text: content.GetText(),
	}, 1, nil
}

// requireSetReadBy refuses a set the ontology doesn't read as not_found, as every denial is.
func (s *Service) requireSetReadBy(ctx context.Context, workspaceID, setID, ontologyID string) error {
	sets, err := s.Foundry.ListFoundryDocumentSets(ctx, &foundryv1.ListFoundryDocumentSetsRequest{WorkspaceId: workspaceID})
	if err != nil {
		return FoundryError(err)
	}
	for _, set := range sets.GetSets() {
		if set.GetId() == setID && slices.ContainsFunc(set.GetReadBy(), func(r *foundryv1.FoundryDocumentSetReader) bool { return r.GetOntologyId() == ontologyID }) {
			return nil
		}
	}
	return errCodeNotFound
}

func FoundryDocumentSet(set *foundryv1.FoundryDocumentSet) FoundryDocumentSetOutput {
	out := FoundryDocumentSetOutput{ID: set.GetId(), Name: set.GetName(), Description: set.GetDescription(), Documents: set.GetDocuments()}
	if c := set.GetConnector(); c != nil {
		out.Name = foundrymodel.ConnectorPartName(c.GetConnectorName(), set.GetName())
		out.Connector = &FoundryDocumentSetConnectorOutput{ConnectorID: c.GetConnectorId(), Stream: c.GetStream(), MaxDocuments: c.GetMaxDocuments()}
	}
	return out
}

// extractionErrorMessages say what each code a failed extraction carries means, as the site's
// failureText does: the load records the code alone, not which limit a too_large document passed.
var extractionErrorMessages = map[foundrymodel.FoundryExtractionErrorCode]string{
	foundrymodel.FoundryExtractionTooLarge: fmt.Sprintf("It is more than a load takes in one document, so the load went on without it and won't retry it: "+
		"its text is past what one read takes, its sections or what the model read from it are more than one write stores, "+
		"or it carries more than %d decisions people made of one kind (%d in all), such as names they linked anywhere in the ontology, "+
		"which depends on the load. Splitting it into smaller documents helps with each.",
		foundrymodel.FoundryExtractKindDecisionsMax, foundrymodel.FoundryExtractAllDecisionsMax),
	foundrymodel.FoundryExtractionUnsupported: "Ontologies don't read its format, or its text couldn't be read.",
	foundrymodel.FoundryExtractionModel:       "The model couldn't read it.",
	foundrymodel.FoundryExtractionStore:       "The database couldn't store what was read.",
}

// modelFailureMessages say why the model couldn't read a document, by the few words for its
// failure class (ai.UnreadReason); any other class is extractionErrorMessages' model sentence.
var modelFailureMessages = map[string]string{
	"provider quota":         "The model provider's quota or credit ran out, so the model couldn't read it.",
	"provider account":       "The model provider refused the account or its model, so the model couldn't read it.",
	"provider busy":          "The model provider was busy, so the model couldn't read it.",
	"too long for the model": "It was too long for the model to read.",
}

// extractionErrorMessage is why a load failed doc's extraction x, in a sentence, and whether a
// load reads it again, as the site's failureText says it; empty for no code, or one this build
// doesn't know. A PDF a load failed with its read's code (unsupported, or too_large before its
// text was read) is its read's: why the read failed, else that a later load reads its text.
func extractionErrorMessage(x *foundryv1.FoundryExtractionError, doc *foundryv1.FoundryDocument) string {
	c, read := foundrymodel.FoundryExtractionErrorCode(x.GetCode()), doc.GetRead()
	pdf := read.GetKind() == foundryv1.FoundryReadKind_FOUNDRY_READ_KIND_PDF ||
		read.GetKind() == foundryv1.FoundryReadKind_FOUNDRY_READ_KIND_UNSPECIFIED && doc.GetMediaType() == "application/pdf"
	// A document whose upload didn't complete, or was deleted, has no read to speak of.
	state := read.GetState()
	if doc.GetStatus() != "uploaded" {
		state = foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_UNSPECIFIED
	}
	ready := state == foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READY
	var why string
	switch {
	case pdf && (c == foundrymodel.FoundryExtractionUnsupported || c == foundrymodel.FoundryExtractionTooLarge && !ready):
		switch state {
		case foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_FAILED:
			why = cmp.Or(read.GetError().GetMessage(), "Its text couldn't be read; read.error_code says why.")
		case foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READY:
			why = "Its text wasn't read when this load ran. The next load reads it."
		default:
			why = "Foundry couldn't read its text."
		}
	case c == foundrymodel.FoundryExtractionModel && x.GetModelFailure() != "":
		why = cmp.Or(modelFailureMessages[ai.UnreadReason(engine.ModelFailure(x.GetModelFailure()))], extractionErrorMessages[c])
	default:
		why = extractionErrorMessages[c]
	}
	if why == "" || !x.GetRetryable() {
		return why
	}
	// A model failure whose class wasn't kept is read again as those Helix reads again on its own.
	if c == foundrymodel.FoundryExtractionModel && ai.Rereads(engine.ModelFailure(x.GetModelFailure())) {
		return why + " Helix tries again on its own."
	}
	return why + " The next load tries again."
}

func (s *Service) FoundryDocument(doc *foundryv1.FoundryDocument) FoundryDocumentOutput {
	out := FoundryDocumentOutput{
		ID: doc.GetId(), Name: doc.GetName(), MediaType: doc.GetMediaType(), SizeBytes: doc.GetSizeBytes(), SHA256: doc.GetSha256(),
		Status: doc.GetStatus(), SetID: doc.GetSetId(), CreatedAt: protoTimestamp(doc.GetCreatedAt()),
	}
	if r := doc.GetRead(); r != nil {
		out.Read = &FoundryFileReadOutput{
			Kind: EnumName(r.GetKind().String(), "FOUNDRY_READ_KIND_"), State: EnumName(r.GetState().String(), "FOUNDRY_FILE_READ_STATE_"),
			Rows: r.Rows, Pages: r.Pages, ErrorCode: r.GetError().GetCode(), ErrorMessage: r.GetError().GetMessage(), Retrying: r.GetRetrying(),
		}
	}
	if src := doc.GetSource(); src != nil {
		out.Source = &FoundryDocumentSourceOutput{
			ExternalID: src.GetExternalId(), Version: src.GetVersion(), URL: src.GetUrl(), At: protoTimestamp(src.GetAt()),
		}
	}
	if x := doc.GetExtraction(); x != nil {
		out.Extraction = &FoundryExtractionOutput{
			Status: x.GetStatus(), DuplicateOf: x.GetDuplicateOf(), ErrorCode: x.GetError().GetCode(),
			ErrorMessage: extractionErrorMessage(x.GetError(), doc), Retryable: x.GetError().GetRetryable(),
			Sections: x.GetSections(), Entities: x.GetEntities(), Facts: x.GetFacts(), Values: x.GetAttributes(), Reviews: x.GetReviews(),
			USDMicros: s.cost(x.GetUsdMicros()), FinishedAt: protoTimestamp(x.GetFinishedAt()), Carried: x.GetResolvedCarried(),
			ValuesHeldBack: x.GetAttributeReviews(), ValueConflicts: x.GetPropConflicts(), ValuesLeftOut: x.GetAttributesOverEntries(), EntitiesCreated: x.GetCreated(),
		}
		for _, n := range x.GetNames() {
			out.Extraction.Names = append(out.Extraction.Names, FoundryExtractionNameOutput{
				Decision: n.GetDecision(), Type: n.GetType(), NormName: n.GetNormName(), DecisionID: n.GetDecisionId(), Outcome: n.GetOutcome(), Reason: n.GetReason(),
			})
		}
	}
	return out
}
