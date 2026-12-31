package integration

import (
	"context"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

type ReviewResolvePayload struct {
	EntityKey string `json:"entity_key,omitempty"`
	NotInData bool   `json:"not_in_data,omitempty"`
}

// PropValuePayload holds one value; integer is a string so every digit of an int64 is kept.
type PropValuePayload struct {
	Null    bool     `json:"null,omitempty"`
	Text    *string  `json:"text,omitempty"`
	Integer *string  `json:"integer,omitempty"`
	Number  *float64 `json:"number,omitempty"`
	Boolean *bool    `json:"boolean,omitempty"`
}

type ReviewDecisionPayload struct {
	Resolve *ReviewResolvePayload `json:"resolve,omitempty"`
	Prop    *PropValuePayload     `json:"prop,omitempty"`
	// Release approves the statement a review holds back, Reject says it, or a value held
	// back, is wrong: each names what was read by its hash (helix_foundry_list_reviews' statement_hash).
	Release *StatementPayload `json:"release,omitempty"`
	Reject  *StatementPayload `json:"reject,omitempty"`
}

type StatementPayload struct {
	StatementHash string `json:"statement_hash"`
}

type SettleReviewPayload struct {
	ReviewID string                `json:"review_id"`
	Decision ReviewDecisionPayload `json:"decision"`
}

type SettleReviewOperation struct {
	payload SettleReviewPayload
	Req     *foundryv1.SettleFoundryReviewRequest
}

func (o SettleReviewOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// note says how far a resolve that chooses an entity reaches. It reads nothing: hosted's tests
// assert a settle's prepare makes no call.
func (o SettleReviewOperation) note(context.Context, *Service) string {
	if o.payload.Decision.Resolve == nil || o.payload.Decision.Resolve.EntityKey == "" {
		return ""
	}
	return resolveReachNote
}

func (o SettleReviewOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	response, err := s.Actions.SettleFoundryReview(ctx, o.Req)
	if err != nil {
		return nil, err
	}
	return FoundryReviewDecision(response.GetDecision()), nil
}

type RemoveReviewDecisionPayload struct {
	DecisionID string `json:"decision_id"`
}

// RemoveReviewDecisionOperation removes a saved review decision. Its confirmation binds the
// decision's id alone: a choice changed under the same id since prepare is removed as it
// stands, and decision is what validating read at execute, just before the delete.
type RemoveReviewDecisionOperation struct {
	payload  RemoveReviewDecisionPayload
	req      *foundryv1.DeleteFoundryReviewDecisionRequest
	decision FoundryReviewDecisionOutput
}

// RemovedReviewDecisionOutput is remove_review_decision's result.
type RemovedReviewDecisionOutput struct {
	Removed    bool   `json:"removed"`
	DecisionID string `json:"decision_id"`
	// Effect is removalEffect: read before the delete, so a forecast of what the store does.
	Effect   string                      `json:"effect"`
	Decision FoundryReviewDecisionOutput `json:"decision"`
}

func (o RemoveReviewDecisionOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

func (o RemoveReviewDecisionOperation) Execute(ctx context.Context, s *Service, _ *Identity, _ string) (any, error) {
	if _, err := s.Actions.DeleteFoundryReviewDecision(ctx, o.req); err != nil {
		return nil, err
	}
	return RemovedReviewDecisionOutput{Removed: true, DecisionID: o.payload.DecisionID, Effect: removalEffect(o.decision), Decision: o.decision}, nil
}

// What removing a decision does to the ontology's current load (removalEffect), as
// DeleteFoundryReviewDecision's store call decides it from the load's own copy.
const (
	// removalTakenBack: a release the load may have written, which it is sent a withdraw of.
	removalTakenBack = "taken_back"
	// removalValueWithdrawn: a value the load holds, sent to it no more.
	removalValueWithdrawn = "value_withdrawn"
	// removalKept: a resolve the load wrote or was made with, whose copy stays in its list.
	removalKept = "kept_until_next_load"
	// removalUnconfirmed: a resolve whose job failed before saying what it did.
	removalUnconfirmed = "unconfirmed"
	// removalListedAgain: a reject, whose claim or value people see again.
	removalListedAgain = "listed_again"
	// removalDropped: nothing of the decision is in the load.
	removalDropped = "dropped"
)

// removalEffect is what removing d does to the current load, from what the list said became
// of d there (its applied, absent while that load's list doesn't hold it). The store decides
// under the ontology's lock, after this read, so it is a forecast: a job that ended in between
// may have written what this calls dropped.
func removalEffect(d FoundryReviewDecisionOutput) string {
	status := ""
	if d.Applied != nil {
		status = d.Applied.Status
	}
	switch d.Kind {
	case "release":
		if d.Applied != nil && d.Applied.TakesBack {
			return removalTakenBack
		}
	case "prop":
		// Every load that holds the value stops being sent it; the current one only if it does.
		if d.Applied != nil {
			return removalValueWithdrawn
		}
	case "reject":
		return removalListedAgain
	case "resolve":
		switch {
		case d.Applied == nil, status == "pending", status == "refused":
			// Not in the load's list, or a copy that wrote nothing: the store drops it.
		case status == "unconfirmed":
			// The store drops this copy too, but its failed job may have linked the name.
			return removalUnconfirmed
		default:
			// Written, or read as the load was made: the copy stays, and every Extract of that
			// load goes on sending the name's link with the documents that write it.
			return removalKept
		}
	}
	return removalDropped
}
