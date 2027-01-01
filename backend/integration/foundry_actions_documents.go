package integration

import (
	"context"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

type UploadDocumentPayload struct {
	SetID     string `json:"set_id"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

type UploadDocumentOperation struct {
	payload UploadDocumentPayload
	Req     *foundryv1.CreateFoundryOntologyDocumentRequest
}

type FoundryUploadOutput struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	// ExpiresAt is when the URL stops taking the bytes; another upload_document gives a new one.
	ExpiresAt string `json:"expires_at"`
}

type UploadDocumentResult struct {
	Document FoundryDocumentOutput `json:"document"`
	// Upload is where to PUT the file's bytes; unset when the Workspace already holds them.
	Upload *FoundryUploadOutput `json:"upload,omitempty"`
	// Routed says an extraction route of the version that reads the document names its set; a
	// document no route names is stored and read by no model.
	Routed bool   `json:"routed"`
	Next   string `json:"next"`
}

func (o UploadDocumentOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// Execute creates the document with the consumed confirmation as its client token, so a
// retried upload finds the same document and a fresh URL.
func (o UploadDocumentOperation) Execute(ctx context.Context, s *Service, _ *Identity, confirmationID string) (any, error) {
	o.Req.ClientToken = confirmationID
	response, err := s.Actions.CreateFoundryOntologyDocument(ctx, o.Req)
	if err != nil {
		return nil, err
	}
	out := UploadDocumentResult{Document: s.FoundryDocument(response.GetDocument()), Routed: response.GetRouted(),
		Next: "The workspace already holds these bytes, as this document (its set_id says where); nothing is left to upload."}
	if upload := response.GetUpload(); upload != nil {
		out.Upload = &FoundryUploadOutput{
			URL: upload.GetUrl(), Method: upload.GetMethod(), Headers: upload.GetHeaders(), ExpiresAt: protoTimestamp(upload.GetExpiresAt()),
		}
		out.Next = "Send the file's exact bytes to upload.url with upload.method and every upload.headers entry before upload.expires_at " +
			"(curl -X PUT --data-binary @<file> -H '<name>: <value>' ... '<url>'), then call " + toolFoundryCompleteUpload + " with the document's id."
	}
	return out, nil
}

type CreateDocumentSetPayload struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type CreateDocumentSetOperation struct {
	payload CreateDocumentSetPayload
	req     *foundryv1.CreateFoundryOntologyDocumentSetRequest
}

func (o CreateDocumentSetOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o CreateDocumentSetOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.CreateFoundryOntologyDocumentSet(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return FoundryDocumentSet(response.GetSet()), nil
}

// UpdateDocumentSetPayload's fields are pointers: an absent field is left as it is, and an empty
// description clears it.
type UpdateDocumentSetPayload struct {
	SetID       string  `json:"set_id"`
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

type UpdateDocumentSetOperation struct {
	payload UpdateDocumentSetPayload
	req     *foundryv1.UpdateFoundryOntologyDocumentSetRequest
}

func (o UpdateDocumentSetOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o UpdateDocumentSetOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.UpdateFoundryOntologyDocumentSet(ctx, o.req)
	if err != nil {
		return nil, err
	}
	return FoundryDocumentSet(response.GetSet()), nil
}

type MoveDocumentPayload struct {
	DocumentID string `json:"document_id"`
	SetID      string `json:"set_id"`
}

type MoveDocumentOperation struct {
	payload MoveDocumentPayload
	req     *foundryv1.MoveFoundryOntologyDocumentRequest
	// workspaceID scopes the move to the ontologies the caller may write (Identity.WithScope).
	workspaceID string
}

func (o MoveDocumentOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o MoveDocumentOperation) Execute(ctx context.Context, s *Service, identity *Identity, _ string) (any, error) {
	response, err := s.Actions.MoveFoundryOntologyDocument(identity.WithScope(ctx, o.workspaceID, true), o.req)
	if err != nil {
		return nil, err
	}
	return FoundryDocumentReadsOutput{Document: s.FoundryDocument(response.GetDocument()), Reads: FoundryDocumentReads(response.GetReads())}, nil
}
