package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/config"
	"github.com/helixdb/helix-foundry/backend/host/ports"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch"
	"github.com/helixdb/helix-foundry/backend/onboarding/companyresearch/calls"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// Company research for a new ontology's goal (package companyresearch): the
// wizard has the workspace's model read the company's website and ask what
// it can't say, then draft the goal from the answers. Both calls answer at
// once, so each runs within researchDeadline, under the site's BFF's
// upstream timeout (60 s).
const (
	// researchDeadline bounds a call, the site's read and the model's
	// calls included: room for a slow or local model.
	researchDeadline = 55 * time.Second
	// finishResearchTimeout bounds recording a call's spend once it ended,
	// however its caller's context ended.
	finishResearchTimeout = 5 * time.Second
)

// researchModel is what a call of company research runs on.
type researchModel struct {
	binding  llm.Binding
	resolved ai.Resolved
}

// ResearchFoundryCompany reads the company's website and has the
// workspace's model research it (companyresearch.ParseResearch): an owner
// or admin's, checked in this order: the caller; the domain
// (companyresearch.NormalizeDomain, INVALID_ARGUMENT in its words); a model
// (requireAI); the caller's hour (CheckFoundryCompanyResearchHour); the
// site's read; the workspace's AI allowance, the caller's hour again and the
// workspace's month with the prompt read (startResearch); then the model's
// call, whose spend is recorded whatever came of it, with the research when
// one was made.
func (s *Service) ResearchFoundryCompany(ctx context.Context, req *foundryv1.ResearchFoundryCompanyRequest) (*foundryv1.ResearchFoundryCompanyResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, researchDeadline)
	defer cancel()
	ws := req.GetWorkspaceId()
	userID, err := s.researchCallerOf(ctx, ws)
	if err != nil {
		return nil, err
	}
	domain, err := companyresearch.NormalizeDomain(req.GetDomain())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	m, err := s.researchModelOf(ctx, ws)
	if err != nil {
		return nil, err
	}
	cfg := s.deps.Cfg.Foundry.Onboarding.Research
	if err := researchRefusal(ws, cfg, s.deps.DB.CheckFoundryCompanyResearchHour(ctx, userID, cfg.PerUserPerHour)); err != nil {
		return nil, err
	}
	site := s.deps.Sites.Fetch(ctx, domain)
	call := calls.Research(m.binding, domain, site)
	row := &foundrymodel.FoundryCompanyResearch{ID: id.New(), WorkspaceID: ws, UserID: userID, Kind: foundrymodel.FoundryCompanyResearchOfSite, Domain: domain}
	spend, err := s.startResearch(ctx, row, m, call.Worst(), cfg)
	if err != nil {
		return nil, err
	}
	research, cost, failure := call.Run(ctx)
	var result json.RawMessage
	if failure == "" {
		if result, err = json.Marshal(research); err != nil {
			failure = "the research couldn't be stored"
		}
	}
	// The row holds the research a goal reads: one it couldn't keep fails.
	if err := s.finishResearch(ctx, row, spend, result, cost, failure); err != nil && failure == "" {
		return nil, status.Errorf(codes.Unavailable, "store the research: %v", err)
	}
	if failure != "" {
		return nil, researchFailed(ws, m.resolved, "Foundry couldn’t research "+domain, failure)
	}
	questions := make([]*foundryv1.FoundryResearchQuestion, 0, len(research.Questions))
	for _, q := range research.Questions {
		questions = append(questions, &foundryv1.FoundryResearchQuestion{Id: q.ID, Question: q.Question, BestGuess: q.BestGuess, Options: q.Options})
	}
	return &foundryv1.ResearchFoundryCompanyResponse{Research: &foundryv1.FoundryCompanyResearch{
		Id: row.ID, Domain: domain, CompanyName: research.CompanyName, Summary: research.Summary, SuggestedName: research.SuggestedName,
		Questions: questions, Sources: research.Sources, Fetched: research.Fetched, CreatedAt: timestamppb.New(row.CreatedAt),
	}}, nil
}

// DraftFoundryGoal drafts a goal, and a name, from a research of the
// workspace's, the person's answers and their data: an owner or admin's,
// checked in this order: the caller; the research (NOT_FOUND unless the
// workspace's and ended with one); the answers and the data
// (INVALID_ARGUMENT); a model; the workspace's AI allowance, the caller's
// hour and the workspace's month with the prompt; then the model's call,
// whose spend is recorded whatever came of it.
func (s *Service) DraftFoundryGoal(ctx context.Context, req *foundryv1.DraftFoundryGoalRequest) (*foundryv1.DraftFoundryGoalResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, researchDeadline)
	defer cancel()
	ws := req.GetWorkspaceId()
	userID, err := s.researchCallerOf(ctx, ws)
	if err != nil {
		return nil, err
	}
	if req.GetResearchId() == "" {
		return nil, status.Error(codes.InvalidArgument, "research_id is required")
	}
	stored, err := s.deps.DB.GetFoundryCompanyResearch(ctx, ws, req.GetResearchId())
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "research not found")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "read the research: %v", err)
	}
	var research companyresearch.Research
	if err := json.Unmarshal(stored.Result, &research); err != nil {
		return nil, status.Errorf(codes.Internal, "read the research: %v", err)
	}
	given := make([]companyresearch.Answer, 0, len(req.GetAnswers()))
	for _, a := range req.GetAnswers() {
		given = append(given, companyresearch.Answer{QuestionID: a.GetQuestionId(), Text: a.GetAnswer()})
	}
	answers, err := research.Answered(given)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if utf8.RuneCountInString(req.GetData()) > companyresearch.MaxData {
		return nil, status.Errorf(codes.InvalidArgument, "data is longer than %d characters", companyresearch.MaxData)
	}
	if summary := strings.TrimSpace(req.GetSummary()); summary != "" {
		if utf8.RuneCountInString(summary) > companyresearch.MaxSummary {
			return nil, status.Errorf(codes.InvalidArgument, "summary is longer than %d characters", companyresearch.MaxSummary)
		}
		research.Summary = summary
	}
	m, err := s.researchModelOf(ctx, ws)
	if err != nil {
		return nil, err
	}
	call := calls.Goal(m.binding, stored.Domain, research, answers, req.GetData())
	row := &foundrymodel.FoundryCompanyResearch{ID: id.New(), WorkspaceID: ws, UserID: userID, Kind: foundrymodel.FoundryCompanyResearchGoal, Domain: stored.Domain}
	spend, err := s.startResearch(ctx, row, m, call.Worst(), s.deps.Cfg.Foundry.Onboarding.Research)
	if err != nil {
		return nil, err
	}
	goal, cost, failure := call.Run(ctx)
	// A goal's row holds its spend alone: one that couldn't be recorded is
	// logged, its reservation still charged, and the goal paid for answered.
	_ = s.finishResearch(ctx, row, spend, nil, cost, failure)
	if failure != "" {
		return nil, researchFailed(ws, m.resolved, "Foundry couldn’t write a goal", failure)
	}
	return &foundryv1.DraftFoundryGoalResponse{Goal: goal.Goal, Name: goal.Name}, nil
}

// researchCallerOf is the owner or admin calling for workspaceID, as
// themselves (personCallerOf): PERMISSION_DENIED for a member, a grantee
// or a service key. Where the host reads no roles, its front end has
// checked them.
func (s *Service) researchCallerOf(ctx context.Context, workspaceID string) (string, error) {
	c, err := s.personCallerOf(ctx, workspaceID)
	switch {
	case status.Code(err) == codes.PermissionDenied:
		// personCallerOf refuses anyone but a person as themselves: a
		// grantee or a service key.
		return "", status.Error(codes.PermissionDenied, "company research is for the workspace's owners and admins, signed in to Foundry as themselves")
	case err != nil:
		return "", err
	case s.deps.People != nil && !c.manager:
		return "", status.Error(codes.PermissionDenied, "only the workspace's owners and admins set up ontologies")
	}
	return c.userID, nil
}

// researchModelOf is the workspace's extraction model, its cheapest task
// model, refused as requireAI refuses.
func (s *Service) researchModelOf(ctx context.Context, workspaceID string) (researchModel, error) {
	if err := s.requireAI(ctx, workspaceID); err != nil {
		return researchModel{}, err
	}
	resolved, err := (&ai.Resolver{DB: s.deps.DB, Keyring: s.deps.ConnectorKeys, Deployment: s.deps.AI, Plans: s.deps.AIPlans}).Resolve(ctx, workspaceID)
	if err != nil {
		return researchModel{}, status.Errorf(codes.Unavailable, "open the workspace's model: %v", err)
	}
	models := s.deps.ResearchModels
	if models == nil {
		models = llm.NewFor
	}
	binding, err := models(resolved, s.deps.AI.Catalog, ai.RoleExtract)
	if err != nil {
		return researchModel{}, status.Errorf(codes.Unavailable, "open the workspace's model: %v", err)
	}
	return researchModel{binding: binding, resolved: resolved}, nil
}

// startResearch records row's call, on m, before it is made, reserving
// worst, the most it can cost (calls.Call.Worst): in the workspace's AI
// allowance, FAILED_PRECONDITION, reason FOUNDRY_AI_ALLOWANCE_USED, once it is
// used up and UNAVAILABLE while running work holds what is left of it; then
// under cfg, its kind's limits (research and goals
// foundry.onboarding.research, plan advice foundry.ontology.plan_advice), as
// researchRefusal says. finishResearch ends what it returns.
func (s *Service) startResearch(ctx context.Context, row *foundrymodel.FoundryCompanyResearch, m researchModel, worst int64,
	cfg config.CompanyResearchConfig) (*allowance.Spend, error) {
	work := foundrymodel.AIWorkResearch
	if row.Kind == foundrymodel.FoundryCompanyResearchPlanAdvice {
		work = foundrymodel.AIWorkPlanAdvice
	}
	opened, err := s.deps.Allowance.Open(ctx, allowance.Run{WorkspaceID: row.WorkspaceID, SubjectID: row.ID, Work: work,
		Payer: m.resolved.Source.Payer(), HoldMicros: worst})
	if err != nil {
		return nil, researchRefusal(row.WorkspaceID, cfg, err)
	}
	var spend *allowance.Spend
	switch opened := opened.(type) {
	case allowance.Held:
		return nil, status.Error(codes.Unavailable, "work that is running holds what is left of this workspace’s AI: try again in a few minutes")
	case allowance.UsedUp:
		reader := allowance.ReaderAdmin
		if s.deps.People != nil {
			if person, err := s.deps.People.Member(ctx, row.WorkspaceID, row.UserID); err == nil && person.Role == ports.RoleOwner {
				reader = allowance.ReaderOwner
			}
		}
		metadata := map[string]string{"workspace_id": row.WorkspaceID}
		if opened.ResetsAt != nil {
			metadata["resets_at"] = opened.ResetsAt.UTC().Format(time.RFC3339)
		}
		return nil, refusal(codes.FailedPrecondition, foundryDomain, "FOUNDRY_AI_ALLOWANCE_USED", opened.Words(reader), metadata)
	case allowance.Admitted:
		spend = opened.Spend
	}
	now := time.Now().UTC()
	if err := s.deps.DB.StartFoundryCompanyResearch(ctx, row, foundrymodel.FoundryCompanyResearchLimits{
		PerUserPerHour: cfg.PerUserPerHour, Since: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC),
		WorstUSDMicros: worst, MonthlyMicros: cfg.MonthlyMicros(),
	}); err != nil {
		spend.Close(ctx, 0)
		return nil, researchRefusal(row.WorkspaceID, cfg, err)
	}
	return spend, nil
}

// researchRefusal is the API's answer to a refusal of the store's, nil for
// none: the caller's hour is RESOURCE_EXHAUSTED, the workspace's month
// FAILED_PRECONDITION, reason FOUNDRY_RESEARCH_BUDGET.
func researchRefusal(workspaceID string, cfg config.CompanyResearchConfig, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, foundrystore.ErrLimitExceeded):
		return status.Errorf(codes.ResourceExhausted, "you can research and draft %d times an hour: try again later, or write the goal yourself", cfg.PerUserPerHour)
	case errors.Is(err, foundrystore.ErrBudgetSpent):
		return foundryPrecondition(workspaceID, "FOUNDRY_RESEARCH_BUDGET",
			"this workspace has used this month’s allowance for company research: write the goal yourself, or try again next month")
	case errors.Is(err, foundrystore.ErrNotFound):
		return status.Error(codes.NotFound, "workspace not found")
	}
	return status.Errorf(codes.Unavailable, "record the research: %v", err)
}

// finishResearch records what row's call spent, in spend too, and its
// result, with a bound of its own, so a call cut short by its caller still
// counts: a call out of time (failure llm.FailureTimeout) keeps its
// reservation unless it reported more. A record that fails is logged, the reservation charged.
func (s *Service) finishResearch(ctx context.Context, row *foundrymodel.FoundryCompanyResearch, spend *allowance.Spend, result json.RawMessage,
	cost int64, failure string) error {
	cutShort := failure == llm.FailureTimeout
	charged := cost
	if cutShort {
		charged = max(cost, row.USDMicros)
	}
	spend.Close(ctx, charged)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishResearchTimeout)
	defer cancel()
	err := s.deps.DB.FinishFoundryCompanyResearch(ctx, row.WorkspaceID, row.ID, result,
		foundrymodel.FoundryCompanyResearchSpend{USDMicros: cost, CutShort: cutShort})
	if err != nil {
		log.From(ctx).Error("record company research failed: the budget keeps its reservation", "err", err, "usd_micros", cost, "kind", row.Kind)
	}
	return err
}

// researchFailed is a model's failure (llm.CallTool's): UNAVAILABLE, reason
// FOUNDRY_RESEARCH_FAILED, naming the provider, and for one out of time
// how long it had.
func researchFailed(workspaceID string, r ai.Resolved, what, failure string) error {
	msg := fmt.Sprintf("%s: %s (%s). Try again, or skip this step.", what, failure, r.Label())
	if failure == llm.FailureTimeout {
		msg = fmt.Sprintf("%s: the model (%s) didn’t answer within %d seconds, which a slow or local model can need more than. Try again, or skip this step.",
			what, r.Label(), int(researchDeadline/time.Second))
	}
	return refusal(codes.Unavailable, foundryDomain, "FOUNDRY_RESEARCH_FAILED", msg, map[string]string{"workspace_id": workspaceID})
}
