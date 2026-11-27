package integration

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/findings"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
)

// The operations on findings and goals, which helix_foundry_prepare_operation
// prepares. They are an owner's or an admin's (the backend refuses anyone
// else, and a restricted member, whatever they send); every one is a person's,
// never a key's. There is no operation that drafts a hunt's criteria: an agent
// writes them itself, from the ontology's schema (helix_foundry_get_context),
// and the server checks them (findings.ParseCriteria here, the schema's Check
// when the operation runs) and says what is wrong.

// FindingOperations are the operations on a finding or a goal.
var FindingOperations = map[string]bool{
	"accept_finding": true, "acknowledge_finding": true, "dismiss_finding": true, "restore_finding": true, "check_finding": true,
	"discover_findings": true, "create_goal": true, "update_goal": true, "archive_goal": true, "confirm_variant": true, "dismiss_variant": true,
}

// FindingPayload is acknowledge_finding's, restore_finding's and check_finding's.
type FindingPayload struct {
	Fingerprint string `json:"fingerprint"`
}

// AcceptFindingPayload is accept_finding's: a decision, and one of its options.
type AcceptFindingPayload struct {
	Fingerprint string `json:"fingerprint"`
	OptionID    string `json:"option_id"`
}

// DismissFindingPayload is dismiss_finding's: a lead's reason is not_a_fit,
// already_handled (it comes back by itself when a later success appears) or
// wrong_match; the reason is required of every dismissal, and ignored for what isn't a lead.
type DismissFindingPayload struct {
	Fingerprint string `json:"fingerprint"`
	Reason      string `json:"reason"`
}

// DiscoverFindingsPayload is discover_findings': a hunt goal to hunt now (at most once a day
// per goal), or none for a run of the ontology (at most once an hour).
type DiscoverFindingsPayload struct {
	GoalID string `json:"goal_id,omitempty"`
}

// GoalTargetPayload is where a metric should be: a decimal in text, its direction and a date.
type GoalTargetPayload struct {
	Value     string `json:"value"`
	Direction string `json:"direction"`
	By        string `json:"by,omitempty"`
}

// GoalMetricPayload is a goal measured by one typed query returning a count or an
// ungrouped aggregate, and where in its answer the number is.
type GoalMetricPayload struct {
	Query   json.RawMessage    `json:"query"`
	Pointer string             `json:"pointer"`
	Target  *GoalTargetPayload `json:"target,omitempty"`
}

// CreateGoalPayload is create_goal's: text alone is an unmeasured goal.
type CreateGoalPayload struct {
	Text   string             `json:"text"`
	Metric *GoalMetricPayload `json:"metric,omitempty"`
	Hunt   json.RawMessage    `json:"hunt,omitempty"`
}

// UpdateGoalPayload is update_goal's: at least one change; a hunt's criteria whole.
type UpdateGoalPayload struct {
	GoalID      string             `json:"goal_id"`
	Text        *string            `json:"text,omitempty"`
	Metric      *GoalMetricPayload `json:"metric,omitempty"`
	Hunt        json.RawMessage    `json:"hunt,omitempty"`
	ExpectedRev *uint32            `json:"expected_rev,omitempty"`
}

// GoalPayload is archive_goal's.
type GoalPayload struct {
	GoalID string `json:"goal_id"`
}

// VariantPayload is confirm_variant's and dismiss_variant's: Rev is the hunt's
// revision read, for a confirmation only.
type VariantPayload struct {
	GoalID  string  `json:"goal_id"`
	Variant string  `json:"variant"`
	Rev     *uint32 `json:"rev,omitempty"`
}

const (
	maxGoalTextChars = 1000
	goalDoc          = " A hunt is the criteria object itself: " + findingsCriteriaDoc
)

// findingsCriteriaDoc says what a hunt is, for the operations' descriptions.
const findingsCriteriaDoc = "{subject, identity?, match: [criterion…], alternatives: [{name, anchor: {…}, absent: […], success?}], rank?}, a standing search: " +
	"a criterion is {name, any: [typed queries of the ontology]} with a date column where its role needs one. Write constants as plain strings, not as the {\"untrusted\": …} the tools show them in. " +
	"The server checks it against the ontology's version and says what is wrong; list_goals shows a hunt's criteria in words (hunt.words) and as they are kept (hunt.criteria)."

var goalDatePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
var goalDecimalPattern = regexp.MustCompile(`^-?\d{1,14}(\.\d{1,6})?$`)

func validGoalText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed != "" && utf8.RuneCountInString(trimmed) <= maxGoalTextChars && !strings.ContainsFunc(trimmed, func(r rune) bool { return unicode.IsControl(r) && r != '\n' })
}

// huntCriteria checks a hunt payload and writes it canonically: the checker's own message
// says what is wrong with it.
func huntCriteria(raw json.RawMessage) (string, error) {
	c, err := findings.ParseCriteria(raw)
	if err != nil {
		return "", err
	}
	canonical, err := c.JSON()
	return string(canonical), err
}

// goalMetric checks a metric payload and builds the request's.
func goalMetric(m *GoalMetricPayload) (*foundryv1.FoundryGoalMetric, error) {
	var query map[string]any
	if decodeExact(m.Query, &query) != nil || query == nil {
		return nil, detailedToolError{code: errCodeInvalidArguments, message: "a metric's query is a typed query object (the query read of " + toolFoundryReadGraph + ")"}
	}
	if m.Pointer != "/count" && m.Pointer != "/value" {
		return nil, detailedToolError{code: errCodeInvalidArguments, message: "a metric's pointer is /count or /value: where the number is in the answer"}
	}
	out := &foundryv1.FoundryGoalMetric{QueryJson: string(mustCanonical(query)), Pointer: m.Pointer}
	if t := m.Target; t != nil {
		direction, ok := enumValue(t.Direction, "FOUNDRY_GOAL_DIRECTION_", foundryv1.FoundryGoalDirection_value)
		if !ok || !goalDecimalPattern.MatchString(t.Value) || t.By != "" && !goalDatePattern.MatchString(t.By) {
			return nil, detailedToolError{code: errCodeInvalidArguments,
				message: "a metric's target is {value: a decimal in text, direction: increase, decrease or hold, by: YYYY-MM-DD, optional}"}
		}
		out.Target = &foundryv1.FoundryGoalTarget{Value: t.Value, Direction: foundryv1.FoundryGoalDirection(direction)}
		if t.By != "" {
			out.Target.By = &t.By
		}
	}
	return out, nil
}

// findingsOperation is an operation on a finding or a goal: what its call answers is shown as
// the tools show it.
type findingsOperation struct {
	payload     any
	workspaceID string
	call        func(ctx context.Context, s *Service) (any, error)
}

func (o findingsOperation) CanonicalPayload() []byte { return mustCanonical(o.payload) }

// Execute runs with the caller's read scope: a re-check and a hunt read the graph as they do.
func (o findingsOperation) Execute(ctx context.Context, s *Service, identity *Identity, _ string) (any, error) {
	return o.call(identity.WithScope(ctx, o.workspaceID, false), s)
}

// validateFindingOperation checks an operation on a finding or a goal's target and payload and
// authorizes the caller for it, as ValidateFoundryOperation does every operation.
func (s *Service) validateFindingOperation(ctx context.Context, identity *Identity, input FoundryOperationInput, raw []byte) (FoundryOperation, error) {
	invalid := func(message string) error { return detailedToolError{code: errCodeInvalidArguments, message: message} }
	workspaceID, ontologyID, ok := CutFoundryTarget(input.Target, "ontology")
	if !ok {
		return nil, invalid(input.Operation + " takes target ontology:<workspace_id>/<ontology_id>")
	}
	// The backend decides who may: owners and admins, never a restricted member.
	done := func(op FoundryOperation, req any, method string) (FoundryOperation, error) {
		if err := s.AuthorizeFoundry(ctx, identity, req, foundryUserOnly, method); err != nil {
			return nil, err
		}
		return op, nil
	}
	findingPayload := func(fingerprint string) bool { return validFingerprint(fingerprint) }
	switch input.Operation {
	case "acknowledge_finding", "restore_finding", "check_finding":
		var payload FindingPayload
		if decodeStrict(raw, &payload) != nil || !findingPayload(payload.Fingerprint) {
			return nil, invalid(input.Operation + " takes payload {fingerprint}: a finding's, as " + toolFoundryListFindings + " gives it")
		}
		switch input.Operation {
		case "acknowledge_finding":
			req := &foundryv1.AcknowledgeFoundryFindingRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Fingerprint: payload.Fingerprint}
			return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
				resp, err := s.Actions.AcknowledgeFoundryFinding(ctx, req)
				return findingResult(resp.GetFinding(), err)
			}}, req, "AcknowledgeFoundryFinding")
		case "restore_finding":
			req := &foundryv1.RestoreFoundryFindingRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Fingerprint: payload.Fingerprint}
			return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
				resp, err := s.Actions.RestoreFoundryFinding(ctx, req)
				return findingResult(resp.GetFinding(), err)
			}}, req, "RestoreFoundryFinding")
		}
		req := &foundryv1.CheckFoundryFindingRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Fingerprint: payload.Fingerprint}
		return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
			resp, err := s.Actions.CheckFoundryFinding(ctx, req)
			if err != nil {
				return nil, err
			}
			return map[string]any{"holds": resp.GetHolds(), "changes": findingWords(resp.GetChanges()), "finding": FoundryFinding(resp.GetFinding())}, nil
		}}, req, "CheckFoundryFinding")
	case "accept_finding":
		var payload AcceptFindingPayload
		if decodeStrict(raw, &payload) != nil || !findingPayload(payload.Fingerprint) || payload.OptionID == "" || len(payload.OptionID) > 64 {
			return nil, invalid("accept_finding takes payload {fingerprint, option_id}: a decision's, and one of its options' ids")
		}
		req := &foundryv1.AcceptFoundryFindingRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Fingerprint: payload.Fingerprint, OptionId: payload.OptionID}
		return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
			resp, err := s.Actions.AcceptFoundryFinding(ctx, req)
			return findingResult(resp.GetFinding(), err)
		}}, req, "AcceptFoundryFinding")
	case "dismiss_finding":
		var payload DismissFindingPayload
		if err := decodeStrict(raw, &payload); err != nil || !findingPayload(payload.Fingerprint) {
			return nil, invalid("dismiss_finding takes payload {fingerprint, reason}: reason is not_a_fit, already_handled or wrong_match")
		}
		reason, known := enumValue(payload.Reason, "FOUNDRY_DISMISS_REASON_", foundryv1.FoundryDismissReason_value)
		if !known {
			return nil, invalid("dismiss_finding's reason is not_a_fit (not what the hunt is after), already_handled (it comes back when a later success appears) or wrong_match (the data is wrong: it counts toward Data health)")
		}
		req := &foundryv1.DismissFoundryFindingRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Fingerprint: payload.Fingerprint,
			Reason: foundryv1.FoundryDismissReason(reason)}
		return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
			resp, err := s.Actions.DismissFoundryFinding(ctx, req)
			return findingResult(resp.GetFinding(), err)
		}}, req, "DismissFoundryFinding")
	case "discover_findings":
		var payload DiscoverFindingsPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs(nil, payload.GoalID) {
			return nil, invalid("discover_findings takes payload {goal_id}: a hunt goal to hunt now (once a day per goal), or none for a run of the ontology (once an hour)")
		}
		req := &foundryv1.DiscoverFoundryFindingsRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, GoalId: payload.GoalID}
		return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
			resp, err := s.Actions.DiscoverFoundryFindings(ctx, req)
			if err != nil {
				return nil, err
			}
			return map[string]any{"due_at": protoTimestamp(resp.GetDueAt())}, nil
		}}, req, "DiscoverFoundryFindings")
	case "create_goal":
		var payload CreateGoalPayload
		malformed := invalid("create_goal takes payload {text, metric, hunt}: text of 1 to 1000 characters, and at most one of a metric ({query, pointer, target}) and a hunt" + goalDoc)
		if decodeStrict(raw, &payload) != nil || !validGoalText(payload.Text) || payload.Metric != nil && len(payload.Hunt) > 0 {
			return nil, malformed
		}
		payload.Text = strings.TrimSpace(payload.Text)
		req := &foundryv1.CreateFoundryGoalRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, Text: payload.Text}
		if err := s.goalKind(&payload.Metric, &payload.Hunt, func(m *foundryv1.FoundryGoalMetric) { req.Kind = &foundryv1.CreateFoundryGoalRequest_Metric{Metric: m} },
			func(criteria string) {
				req.Kind = &foundryv1.CreateFoundryGoalRequest_Hunt{Hunt: &foundryv1.FoundryGoalHuntInput{CriteriaJson: criteria}}
			}); err != nil {
			return nil, err
		}
		return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
			resp, err := s.Actions.CreateFoundryGoal(ctx, req)
			return goalResult(resp.GetGoal(), err)
		}}, req, "CreateFoundryGoal")
	case "update_goal":
		var payload UpdateGoalPayload
		malformed := invalid("update_goal takes payload {goal_id, text, metric, hunt, expected_rev}: at least a new text, a metric or a hunt's whole criteria (not a metric and a hunt), " +
			"and the hunt's rev you read as expected_rev, which is refused if it moved" + goalDoc)
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.GoalID}) || payload.Text == nil && payload.Metric == nil && len(payload.Hunt) == 0 ||
			payload.Metric != nil && len(payload.Hunt) > 0 || payload.Text != nil && !validGoalText(*payload.Text) {
			return nil, malformed
		}
		req := &foundryv1.UpdateFoundryGoalRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, GoalId: payload.GoalID, ExpectedRev: payload.ExpectedRev}
		if payload.Text != nil {
			text := strings.TrimSpace(*payload.Text)
			payload.Text, req.Text = &text, &text
		}
		if err := s.goalKind(&payload.Metric, &payload.Hunt, func(m *foundryv1.FoundryGoalMetric) { req.Kind = &foundryv1.UpdateFoundryGoalRequest_Metric{Metric: m} },
			func(criteria string) {
				req.Kind = &foundryv1.UpdateFoundryGoalRequest_Hunt{Hunt: &foundryv1.FoundryGoalHuntInput{CriteriaJson: criteria}}
			}); err != nil {
			return nil, err
		}
		return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
			resp, err := s.Actions.UpdateFoundryGoal(ctx, req)
			return goalResult(resp.GetGoal(), err)
		}}, req, "UpdateFoundryGoal")
	case "archive_goal":
		var payload GoalPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.GoalID}) {
			return nil, invalid("archive_goal takes payload {goal_id}")
		}
		req := &foundryv1.ArchiveFoundryGoalRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, GoalId: payload.GoalID}
		return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
			resp, err := s.Actions.ArchiveFoundryGoal(ctx, req)
			return goalResult(resp.GetGoal(), err)
		}}, req, "ArchiveFoundryGoal")
	case "confirm_variant", "dismiss_variant":
		var payload VariantPayload
		if decodeStrict(raw, &payload) != nil || !ValidIDs([]string{payload.GoalID}) || payload.Variant == "" || len(payload.Variant) > 128 ||
			(input.Operation == "confirm_variant") != (payload.Rev != nil) {
			return nil, invalid("confirm_variant takes payload {goal_id, variant, rev}: a hunt's pending variant (" + toolFoundryListGoals + ") and the hunt's rev you read, " +
				"refused if the criteria moved; dismiss_variant takes {goal_id, variant}")
		}
		if input.Operation == "dismiss_variant" {
			req := &foundryv1.DismissFoundryHuntVariantRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, GoalId: payload.GoalID, Variant: payload.Variant}
			return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
				resp, err := s.Actions.DismissFoundryHuntVariant(ctx, req)
				return goalResult(resp.GetGoal(), err)
			}}, req, "DismissFoundryHuntVariant")
		}
		req := &foundryv1.ConfirmFoundryHuntVariantRequest{WorkspaceId: workspaceID, OntologyId: ontologyID, GoalId: payload.GoalID, Variant: payload.Variant, Rev: *payload.Rev}
		return done(findingsOperation{payload: payload, workspaceID: workspaceID, call: func(ctx context.Context, s *Service) (any, error) {
			resp, err := s.Actions.ConfirmFoundryHuntVariant(ctx, req)
			return goalResult(resp.GetGoal(), err)
		}}, req, "ConfirmFoundryHuntVariant")
	}
	return nil, invalid("unsupported Foundry operation")
}

// goalKind checks a goal payload's metric or hunt and hands the request its kind; a hunt is
// kept canonically in the payload, so what is prepared is what is run.
func (s *Service) goalKind(metric **GoalMetricPayload, hunt *json.RawMessage, setMetric func(*foundryv1.FoundryGoalMetric), setHunt func(string)) error {
	switch {
	case *metric != nil:
		m, err := goalMetric(*metric)
		if err != nil {
			return err
		}
		(*metric).Query = json.RawMessage(m.GetQueryJson())
		setMetric(m)
	case len(*hunt) > 0:
		criteria, err := huntCriteria(*hunt)
		if err != nil {
			return detailedToolError{code: errCodeInvalidArguments, message: "the hunt's criteria: " + err.Error()}
		}
		*hunt = json.RawMessage(criteria)
		setHunt(criteria)
	}
	return nil
}

// findingResult is the finding an operation made or changed; a restored lead comes back with
// none (its row is deleted and its hunt makes it again).
func findingResult(f *foundryv1.FoundryFinding, err error) (any, error) {
	switch {
	case err != nil:
		return nil, err
	case f == nil || f.GetFingerprint() == "":
		return map[string]any{"restored": true}, nil
	}
	return FoundryFinding(f), nil
}

func goalResult(g *foundryv1.FoundryGoal, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return FoundryGoal(g), nil
}
