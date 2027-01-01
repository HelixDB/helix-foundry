package integration

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (s *Service) AskFoundryQuestion(
	ctx context.Context, identity *Identity, call *Call, input AskFoundryInput,
) (FoundryQuestionOutput, int, error) {
	started := time.Now() // the wait is bounded from here
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID}, input.ThreadID, input.LoadID, input.WorkflowRunID) ||
		strings.TrimSpace(input.Question) == "" || input.ClientToken == "" {
		return FoundryQuestionOutput{}, 0, errCodeInvalidArguments
	}
	scope, err := askScope(input.Scope)
	if err != nil {
		return FoundryQuestionOutput{}, 0, err
	}
	req := &foundryv1.AskFoundryQuestionRequest{
		WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, LoadId: input.LoadID, ThreadId: input.ThreadID,
		Question: input.Question, ClientToken: input.ClientToken, WorkflowRunId: input.WorkflowRunID, ValidAt: input.ValidAt, Scope: scope,
	}
	if input.Focus != nil {
		focus, err := json.Marshal(input.Focus)
		if err != nil {
			return FoundryQuestionOutput{}, 0, errCodeInvalidArguments
		}
		req.FocusJson = string(focus)
	}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"AskFoundryQuestion", "GetFoundryQuestion"); err != nil {
		return FoundryQuestionOutput{}, 0, err
	}
	asked, err := s.Foundry.AskFoundryQuestion(ctx, req)
	if err != nil {
		return FoundryQuestionOutput{}, 0, FoundryError(err)
	}
	call.QuestionID = asked.GetQuestion().GetId()
	if s.OnAsked != nil {
		s.OnAsked(ctx, input.OntologyID, asked.GetQuestion().GetId())
	}
	question, err := s.WaitForQuestion(ctx, started, &foundryv1.GetFoundryQuestionRequest{
		WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: asked.GetQuestion().GetId(),
	}, asked.GetQuestion(), false)
	if err != nil {
		return FoundryQuestionOutput{}, 0, FoundryError(err)
	}
	out := s.FoundryQuestion(question)
	out.view = s.questionView(input.WorkspaceID, input.OntologyID, question)
	return out, 1, nil
}

func (s *Service) GetFoundryQuestion(
	ctx context.Context, identity *Identity, call *Call, input GetFoundryQuestionInput,
) (FoundryQuestionOutput, int, error) {
	started := time.Now() // the wait is bounded from here
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.QuestionID}) {
		return FoundryQuestionOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.GetFoundryQuestionRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: input.QuestionID}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"GetFoundryQuestion"); err != nil {
		return FoundryQuestionOutput{}, 0, err
	}
	response, err := s.Foundry.GetFoundryQuestion(ctx, req)
	if err != nil {
		return FoundryQuestionOutput{}, 0, FoundryError(err)
	}
	call.QuestionID = response.GetQuestion().GetId()
	question, err := s.WaitForQuestion(ctx, started, req, response.GetQuestion(), input.IncludeOutputs)
	if err != nil {
		return FoundryQuestionOutput{}, 0, FoundryError(err)
	}
	out := s.FoundryQuestion(question)
	out.view = s.questionView(input.WorkspaceID, input.OntologyID, question)
	if !input.IncludeOutputs || len(out.view.Outputs) == 0 {
		return out, 1, nil
	}
	out.VisualOutputs = make(map[string]any, len(out.view.Outputs))
	for id, output := range out.view.Outputs {
		out.VisualOutputs[id] = UntrustedJSON(string(output))
	}
	// The answer view reads them from visual_outputs then, so the result carries them once in
	// structuredContent (and once in its JSON text), not again in _meta.
	out.view.Outputs = nil
	return out, 1, nil
}

// WaitForQuestion waits for the question to be done, or hands it to a task when the call's client
// takes tasks; outputs is whether that task's result carries the visuals' outputs.
func (s *Service) WaitForQuestion(ctx context.Context, started time.Time, req *foundryv1.GetFoundryQuestionRequest, question *foundryv1.FoundryQuestion, outputs bool) (*foundryv1.FoundryQuestion, error) {
	return waitOrTask(ctx, s, started, s.questionWait(), question, func(q *foundryv1.FoundryQuestion) bool { return !QuestionDone(q.GetStatus()) },
		func(ctx context.Context) (*foundryv1.FoundryQuestion, error) {
			response, err := s.Foundry.GetFoundryQuestion(ctx, req)
			return response.GetQuestion(), err
		},
		questionTask{req.GetWorkspaceId(), req.GetOntologyId(), req.GetId(), outputs},
		func(q *foundryv1.FoundryQuestion) string { return "Question " + q.GetStatus() })
}

// questionWait is how long ask and get_question wait for a question to end: QuestionWait, else
// Wait, else defaultFoundryWait.
func (s *Service) questionWait() time.Duration {
	return cmp.Or(s.QuestionWait, s.Wait, defaultFoundryWait)
}

// waitWords is a wait in words, for a tool's description: "25 seconds", "6 minutes".
func waitWords(d time.Duration) string {
	if d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return fmt.Sprintf("%d seconds", d/time.Second)
}

// jobWait is how long the get tools asked to wait on a generation, load or sync wait: JobWait,
// else Wait, else defaultFoundryWait.
func (s *Service) jobWait() time.Duration {
	return cmp.Or(s.JobWait, s.Wait, defaultFoundryWait)
}

// waitWhile gets what it waits on again while live holds of it, after each of s.Polls in
// turn (the last repeating), and returns it as it last stood once live no longer holds or
// bound (s.Wait when 0, else defaultFoundryWait) has passed since started, the call's start.
// That bound is hard: the looks run under its deadline, so one in flight at it is cut. A look
// that fails, cut or not, leaves the last one read, which the agent reads again by calling again.
// A deadline on ctx, or s.WaitDeadline, ends the wait too, waitDeadlineMargin early so there is
// time to answer with what was read; only the caller hanging up is an error, since it is the deadline's error that
// would lose a running question's ID. After each look, a client that asked for progress (a
// progressToken) is told what say makes of it, so one that resets its timeout on progress keeps
// waiting. Ask and get_question always wait; the get tools of a generation, load or sync when
// asked to.
func waitWhile[T any](ctx context.Context, s *Service, started time.Time, bound time.Duration, current T, live func(T) bool,
	get func(context.Context) (T, error), say func(T) string) (T, error) {
	duration, polls := cmp.Or(bound, s.Wait, defaultFoundryWait), s.Polls
	if len(polls) == 0 {
		polls = defaultFoundryPolls
	}
	end := started.Add(duration)
	deadline, bounded := ctx.Deadline()
	if !s.WaitDeadline.IsZero() && (!bounded || s.WaitDeadline.Before(deadline)) {
		deadline, bounded = s.WaitDeadline, true
	}
	if bounded && deadline.Add(-waitDeadlineMargin).Before(end) {
		end = deadline.Add(-waitDeadlineMargin)
	}
	wait, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	req, _ := ctx.Value(toolRequestKey{}).(*mcp.CallToolRequest)
	var token any
	if req != nil && req.Session != nil && req.Params != nil {
		token = req.Params.GetProgressToken()
	}
	var zero T
	for look := 0; live(current); look++ {
		select {
		case <-wait.Done():
			if err := ctx.Err(); errors.Is(err, context.Canceled) {
				return zero, err
			}
			return current, nil
		case <-time.After(polls[min(look, len(polls)-1)]):
		}
		next, err := get(wait)
		if err := ctx.Err(); errors.Is(err, context.Canceled) {
			return zero, err
		}
		if err != nil {
			return current, nil
		}
		current = next
		if token != nil {
			// Progress is a courtesy: a client that can't take it still gets the answer.
			_ = req.Session.NotifyProgress(wait, &mcp.ProgressNotificationParams{
				ProgressToken: token, Progress: float64(look + 1), Message: say(current),
			})
		}
	}
	return current, nil
}

func QuestionDone(status string) bool {
	switch status {
	case "answered", "cannot_answer", "failed", "cancelled":
		return true
	}
	return false
}

func (s *Service) ListFoundryQuestions(
	ctx context.Context, identity *Identity, call *Call, input ListFoundryQuestionsInput,
) (ListFoundryQuestionsOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID}, input.ThreadID) || len(input.PageToken) > 1024 {
		return ListFoundryQuestionsOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.ListFoundryQuestionsRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, ThreadId: input.ThreadID, PageToken: input.PageToken}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"ListFoundryQuestions"); err != nil {
		return ListFoundryQuestionsOutput{}, 0, err
	}
	response, err := s.Foundry.ListFoundryQuestions(ctx, req)
	if err != nil {
		return ListFoundryQuestionsOutput{}, 0, FoundryError(err)
	}
	out := ListFoundryQuestionsOutput{
		ContentTrust: contentTrustUntrusted, NextPage: response.GetNextPageToken(), Questions: make([]FoundryQuestionOutput, 0, len(response.GetQuestions())),
	}
	for _, q := range response.GetQuestions() {
		question := s.FoundryQuestion(q)
		question.ContentTrust, question.Result = "", nil
		out.Questions = append(out.Questions, question)
	}
	if budget := response.GetBudget(); budget != nil {
		out.Budget = &FoundryQuestionBudgetOutput{
			Unmetered: s.ShowsCosts && budget.GetUnmetered(), MaxSteps: budget.GetMaxSteps(), MaxWallSecs: budget.GetMaxWallSecs(),
			ConcurrentLimit: budget.GetConcurrentLimit(), HourlyLimit: budget.GetHourlyLimit(),
		}
		if !budget.GetUnmetered() {
			out.Budget.SpentUSDMicros, out.Budget.ReservedUSDMicros = s.cost(budget.GetSpentUsdMicros()), s.cost(budget.GetReservedUsdMicros())
			out.Budget.QuestionUSDMicros = s.cost(budget.GetQuestionUsdMicros())
			if monthly := budget.GetMonthlyUsdMicros(); monthly > 0 {
				out.Budget.MonthlyUSDMicros = s.cost(monthly)
			}
		}
	}
	return out, len(out.Questions), nil
}

func (s *Service) CancelFoundryQuestion(
	ctx context.Context, identity *Identity, call *Call, input CancelFoundryQuestionInput,
) (FoundryQuestionOutput, int, error) {
	call.ResourceKind, call.ResourceID = "ontology", input.OntologyID
	if !ValidIDs([]string{input.WorkspaceID, input.OntologyID, input.QuestionID}) {
		return FoundryQuestionOutput{}, 0, errCodeInvalidArguments
	}
	req := &foundryv1.CancelFoundryQuestionRequest{WorkspaceId: input.WorkspaceID, OntologyId: input.OntologyID, Id: input.QuestionID}
	if err := s.AuthorizeFoundry(ctx, identity, req, QueryRead,
		"CancelFoundryQuestion"); err != nil {
		return FoundryQuestionOutput{}, 0, err
	}
	response, err := s.Actions.CancelFoundryQuestion(ctx, req)
	if err != nil {
		return FoundryQuestionOutput{}, 0, FoundryError(err)
	}
	return s.FoundryQuestion(response.GetQuestion()), 1, nil
}

func (s *Service) FoundryQuestion(q *foundryv1.FoundryQuestion) FoundryQuestionOutput {
	out := FoundryQuestionOutput{
		ContentTrust: contentTrustUntrusted, ID: q.GetId(), ThreadID: q.GetThreadId(), LoadID: q.GetLoadId(), Question: q.GetQuestion(),
		ValidAt: q.GetValidAt(), Scope: questionScope(q.GetScope()), Status: q.GetStatus(), Done: QuestionDone(q.GetStatus()), Error: q.GetError(), Attempts: q.GetAttempts(), USDMicros: s.cost(q.GetUsdMicros()),
		CreatedAt: protoTimestamp(q.GetCreatedAt()), FinishedAt: protoTimestamp(q.GetFinishedAt()),
	}
	if earlier := earlierAttemptsMicros(q); earlier > 0 {
		out.EarlierAttemptsUSDMicros = s.cost(earlier)
	}
	if q.GetResultJson() != "" {
		// A result's outputs are up to 512 KiB of rows for the website's visuals, so a question
		// stays a few KB of tool output: get_question adds its visuals' outputs only when asked.
		out.Result = s.withoutUsage(UntrustedJSON(string(engine.WithoutOutputs(json.RawMessage(q.GetResultJson())))))
	}
	return out
}

// withoutUsage leaves the tokens and dollars an engine result says it used (its top-level
// usage) out of it, unless the host shows costs.
func (s *Service) withoutUsage(result any) any {
	if fields, ok := result.(map[string]any); ok && !s.ShowsCosts {
		delete(fields, "usage")
	}
	return result
}

// earlierAttemptsMicros is what q's attempts before the one that gave its result were charged:
// its usd_micros less what the result says it spent. Only the settle that stores a result adds
// the result's usage (the ask worker's round of usage.usd), so the rest is earlier attempts':
// what one that stopped before a result had spent, or what a result that wasn't kept said. 0 without a result or its usage, and for a difference under 2 micros: a rounding of
// the stored number, not a charge.
func earlierAttemptsMicros(q *foundryv1.FoundryQuestion) int64 {
	var result struct {
		Usage *struct {
			USD *float64 `json:"usd"`
		} `json:"usage"`
	}
	if q.GetResultJson() == "" || json.Unmarshal([]byte(q.GetResultJson()), &result) != nil || result.Usage == nil || result.Usage.USD == nil {
		return 0
	}
	earlier := q.GetUsdMicros() - int64(math.Round(*result.Usage.USD*1e6))
	if earlier < 2 {
		return 0
	}
	return earlier
}
