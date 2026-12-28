package integration

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

func (s *Service) ListFoundryReviewDecisions(
	ctx context.Context, identity *Identity, call *Call, input ListFoundryReviewDecisionsInput,
) (ListFoundryReviewDecisionsOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID}) || len(input.PageToken) > 1024 {
		return ListFoundryReviewDecisionsOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.ListFoundryReviewDecisionsRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, PageToken: input.PageToken,
		IncludeWithdraws: true}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"ListFoundryReviewDecisions"); err != nil {
		return ListFoundryReviewDecisionsOutput{}, 0, err
	}
	response, err := s.Foundry.ListFoundryReviewDecisions(ctx, req)
	if err != nil {
		return ListFoundryReviewDecisionsOutput{}, 0, FoundryError(err)
	}
	out := ListFoundryReviewDecisionsOutput{
		ContentTrust: contentTrustUntrusted, NextPage: response.GetNextPageToken(), Decisions: make([]FoundryReviewDecisionOutput, 0, len(response.GetDecisions())),
	}
	for _, d := range response.GetDecisions() {
		out.Decisions = append(out.Decisions, FoundryReviewDecision(d))
	}
	return out, len(out.Decisions), nil
}

func (s *Service) ListFoundryReviews(
	ctx context.Context, identity *Identity, call *Call, input ListFoundryReviewsInput,
) (ListFoundryReviewsOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID}, input.LoadID) || len(input.PageToken) > 160 || len(input.ReviewKeys) > 50 {
		return ListFoundryReviewsOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.ListFoundryReviewsRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, ReviewKeys: input.ReviewKeys,
		PageToken: input.PageToken, LoadId: input.LoadID}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead, "ListFoundryReviews"); err != nil {
		return ListFoundryReviewsOutput{}, 0, err
	}
	response, err := s.Foundry.ListFoundryReviews(ctx, req)
	if err != nil {
		return ListFoundryReviewsOutput{}, 0, FoundryError(err)
	}
	out := ListFoundryReviewsOutput{ContentTrust: contentTrustUntrusted, LoadID: response.GetLoadId(), NextPage: response.GetNextPageToken(),
		Reviews: make([]FoundryReviewOutput, 0, len(response.GetReviews()))}
	for _, r := range response.GetReviews() {
		out.Reviews = append(out.Reviews, FoundryReview(r))
	}
	return out, len(out.Reviews), nil
}

// FoundryReview is a review as the tools show it; a value that isn't JSON is left out.
func FoundryReview(r *foundryv1.FoundryReview) FoundryReviewOutput {
	settle := EnumName(r.GetSettle().String(), "FOUNDRY_REVIEW_SETTLE_")
	if r.GetSettle() == foundryv1.FoundryReviewSettle_FOUNDRY_REVIEW_SETTLE_UNSPECIFIED {
		settle = "none"
	}
	out := FoundryReviewOutput{
		ReviewKey: r.GetReviewKey(), Reason: r.GetReason(), Settle: settle, Type: r.GetType(), DocID: r.GetDocId(), Quote: r.GetQuote(),
		NormName: r.GetNormName(), Candidates: r.GetCandidates(), EntityKey: r.GetEntityKey(), Prop: r.GetProp(), Link: r.GetLink(),
		Statement: r.GetStatementJson(), StatementHash: r.GetStatementHash(), Confidence: r.Confidence, NotApprovable: r.GetNotApprovable(),
	}
	if span := r.GetSpan(); span != nil {
		out.Section, out.Start, out.End = &span.Section, &span.Start, &span.End
	}
	entity := func(e *foundryv1.FoundryReviewEntity) FoundryReviewEntityOutput {
		return FoundryReviewEntityOutput{Type: e.GetType(), EntityKey: e.GetEntityKey(), NormName: e.GetNormName(), Name: e.GetName()}
	}
	for _, e := range r.GetEntities() {
		out.Entities = append(out.Entities, entity(e))
	}
	// Numbers as written, so every digit of an integer is kept.
	decode := func(valueJSON string) (any, bool) {
		decoder := json.NewDecoder(strings.NewReader(valueJSON))
		decoder.UseNumber()
		var value any
		return value, decoder.Decode(&value) == nil
	}
	for _, v := range r.GetValues() {
		if value, ok := decode(v.GetValueJson()); ok {
			out.Values = append(out.Values, FoundryReviewValueOutput{Value: value, DocID: v.GetDocId(), Quote: v.GetQuote()})
		}
	}
	if row := r.GetRow(); row != nil {
		named := func(e *foundryv1.FoundryReviewEntity) *FoundryReviewEntityOutput {
			if e == nil {
				return nil
			}
			out := entity(e)
			return &out
		}
		out.Row = &FoundryReviewRowOutput{Kind: row.GetKind(), SourceID: row.GetSourceId(), Mapping: row.GetMapping(), RowKey: row.GetRowKey(),
			WaitsFor: named(row.GetWaitsFor()), Link: row.GetLink(), Subject: named(row.GetSubject()), Object: named(row.GetObject()), Prop: row.GetProp()}
		if value, ok := decode(row.GetValueJson()); ok {
			out.Row.Value = value
		}
	}
	return out
}

// FoundryDecisionAppliedOutput is what became of a decision in the ontology's current load.
type FoundryDecisionAppliedOutput struct {
	Status string `json:"status" jsonschema:"A release: pending, written, refused, missed or unconfirmed (its job failed before saying). A value: pending, applied or unconfirmed. A resolve: pending, written (reason not_asked: nothing in the load asked about the name any more), refused (reason: the engine's word, as an extraction name's reason, or not_named, or no_word: its job ended without word of its document, and the next load applies it) or unconfirmed. A withdraw: pending, withdrawn (the claim is held again), not_written (the load held nothing the approval wrote), refused (what the approval wrote stays) or unconfirmed (no word came: its job failed, and the ontology's next job sends it again; or, with not_replayed, its document's saved reading can't be reused, so no word can come while this load is current and the next load won't write the approval; or, with document_failed, the next approval or take-back in its document sends it again). Empty: the load read it when it was made and no job said what became of it."`
	Reason string `json:"reason,omitempty" jsonschema:"Why it was refused, in the engine's word or the backend's (document_changed: the load holds the claim's document with other text than the claim was read in, so it can't write it; a new load reads the new text and writes it where its commit holds the same claim, and otherwise the claim must be found and approved again in that load's reviews); when unconfirmed, why no word came (job_failed, or of a withdraw not_replayed or document_failed)."`
	At     string `json:"at,omitempty" jsonschema:"When a job said so."`
	// TakesBack is of a release: removing it takes it back from the current load.
	TakesBack bool `json:"takes_back,omitempty" jsonschema:"Of a release: the current load may have written it, so removing the decision takes it back from that load rather than only dropping it."`
}

func FoundryReviewDecision(d *foundryv1.FoundryReviewDecision) FoundryReviewDecisionOutput {
	out := FoundryReviewDecisionOutput{
		ID: d.GetId(), Kind: d.GetKind(), Type: d.GetType(), DocID: d.GetDocId(), NormName: d.GetNormName(), EntityKey: d.GetEntityKey(),
		Prop: d.GetProp(), ClaimKey: d.GetClaimKey(), ClaimSection: d.ClaimSection, ClaimStart: d.ClaimStart, ClaimEnd: d.ClaimEnd, StatementHash: d.GetStatementHash(),
		DecidedByUserID: d.GetDecidedByUserId(), DecidedAt: protoTimestamp(d.GetDecidedAt()), Drawn: d.GetDrawn(),
	}
	if a := d.GetApplied(); a != nil {
		out.Applied = &FoundryDecisionAppliedOutput{Status: a.GetStatus(), Reason: a.GetReason(), At: protoTimestamp(a.GetAt()), TakesBack: a.GetTakesBack()}
	}
	switch value := d.GetValue().GetValue().(type) {
	case *foundryv1.FoundryPropValue_Null:
		out.Value = map[string]any{"null": true}
	case *foundryv1.FoundryPropValue_Text:
		out.Value = map[string]any{"text": value.Text}
	case *foundryv1.FoundryPropValue_Integer:
		// As a string, so every digit past 2^53 is kept.
		out.Value = map[string]any{"integer": strconv.FormatInt(value.Integer, 10)}
	case *foundryv1.FoundryPropValue_Number:
		out.Value = map[string]any{"number": value.Number}
	case *foundryv1.FoundryPropValue_Boolean:
		out.Value = map[string]any{"boolean": value.Boolean}
	}
	return out
}
