package api

import (
	"context"
	"math"
	"time"

	"github.com/helixdb/helix-foundry/backend/config"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GetFoundryUsage returns the workspace's AI spend this UTC calendar month by
// task, with each task's cap, read as the caps read it (review advice as
// the graph worker's advisor reads its budget): loads as the graph
// worker's budget (config.FoundryGraphConfig.MonthBudget, jobs created this
// month), API sources' extraction no person started as their allowance
// (config.FoundryConfig.SetAllowances, the workspace's share), and questions
// as the questions budget (spent, and what running ones reserve, charged
// this month). Own-key spend is in each sum, priced as the workspace's AI
// setting prices it: the caps count it too. Drafts record tokens, not
// dollars, and titles no spend at all, so neither has an entry. Authz has
// checked the caller may read the workspace. Loads' and questions' spend
// also comes by UTC day (ListFoundryUsageDays), and the response carries
// the fixed limits every workspace has (foundryLimits).
func (s *Service) GetFoundryUsage(ctx context.Context, req *foundryv1.GetFoundryUsageRequest) (*foundryv1.FoundryUsageResponse, error) {
	ws := req.GetWorkspaceId()
	if ws == "" {
		return nil, status.Error(codes.InvalidArgument, "workspace_id is required")
	}
	// One moment for every sum, so a read across midnight UTC on the 1st
	// can't mix two months.
	now := time.Now()
	cfg := s.deps.Cfg.FoundryAt(now)
	month := cfg.Graph.MonthBudget(now)
	loads, err := s.deps.DB.SumFoundryGraphJobSpend(ctx, ws, month.Since)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sum loads spend: %v", err)
	}
	// Every event source's sets, Clay sources' too, spend the API sources' allowance, which the
	// store sums under the events kind (allowanceKind folds clay into it). events-only:
	sources, err := s.deps.DB.SumFoundryDocumentSetSpend(ctx, ws, foundrymodel.ConnectorKindEvents, month.Since)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sum API sources spend: %v", err)
	}
	questions, err := s.deps.DB.SumFoundryQuestionSpend(ctx, ws, month.Since)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sum questions spend: %v", err)
	}
	assessments, err := s.deps.DB.SumFoundryWorkflowAssessmentSpend(ctx, ws, month.Since)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sum use case assessments spend: %v", err)
	}
	advice, err := s.deps.DB.SumFoundryReviewAdviceSpend(ctx, ws, month.Since)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "sum review advice spend: %v", err)
	}
	// Deep reads show only where they are on; their reservation is what
	// live reads may still spend on the workspace's model now.
	var deep *foundryv1.FoundryUsageEntry
	var deepSpent int64
	if cfg.Documents.DeepRead.Enabled {
		// A setting that can't be read now still has its month's budget:
		// the reservation then counts no worst case.
		plan, _ := s.deepReadPlanOf(ctx, ws)
		spend, err := s.deps.DB.SumFoundryDeepReadSpend(ctx, ws, plan.budget)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "sum deep reads spend: %v", err)
		}
		deepSpent = spend.SpentMicros
		deep = &foundryv1.FoundryUsageEntry{Task: foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_DEEP_READS, SpentUsdMicros: spend.SpentMicros,
			ReservedUsdMicros: spend.ReservedMicros, CapUsdMicros: plan.budget.CapMicros.Limit()}
	}
	spentDays, err := s.deps.DB.ListFoundryUsageDays(ctx, ws, month.Since)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list usage days: %v", err)
	}
	days := make([]*foundryv1.FoundryUsageDay, 0, len(spentDays))
	for _, d := range spentDays {
		task, ok := usageDayTasks[d.Task]
		if !ok {
			return nil, status.Errorf(codes.Internal, "usage day of unknown task %q", d.Task)
		}
		days = append(days, &foundryv1.FoundryUsageDay{Day: timestamppb.New(d.Day), Task: task, SpentUsdMicros: d.USDMicros})
	}
	// events-only: the allowance every event source shares is the API sources'.
	sourcesCap := cfg.SetAllowances()[foundrymodel.ConnectorKindEvents].WorkspaceMicros
	usage := &foundryv1.FoundryUsage{
		MonthStart: timestamppb.New(month.Since),
		ResetsAt:   timestamppb.New(month.Since.AddDate(0, 1, 0)),
		// API sources' spend is part of the loads'.
		TotalUsdMicros: loads + questions.SpentMicros + assessments + advice + deepSpent,
		Tasks: []*foundryv1.FoundryUsageEntry{
			{Task: foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_LOADS, SpentUsdMicros: loads, CapUsdMicros: month.CapMicros.Limit()},
			{Task: foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_API_SOURCES, SpentUsdMicros: sources, CapUsdMicros: sourcesCap.Limit()},
			{
				Task: foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_QUESTIONS, SpentUsdMicros: questions.SpentMicros,
				ReservedUsdMicros: questions.ReservedMicros, CapUsdMicros: cfg.Ask.MonthlyMicros().Limit(),
			},
			{Task: foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS, SpentUsdMicros: assessments, CapUsdMicros: cfg.Workflows.Assess.MonthlyMicros().Limit()},
			{Task: foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_REVIEW_ADVICE, SpentUsdMicros: advice, CapUsdMicros: cfg.Reviews.Advise.MonthlyMicros().Limit()},
		},
		Days: days,
	}
	if deep != nil {
		usage.Tasks = append(usage.Tasks, deep)
	}
	return &foundryv1.FoundryUsageResponse{Usage: usage, Limits: foundryLimits(&cfg, s.deps.Cfg.Host)}, nil
}

// usageDayTasks are the tasks whose spend splits by day.
var usageDayTasks = map[foundrymodel.FoundryUsageDayTask]foundryv1.FoundryUsageTask{
	foundrymodel.FoundryUsageDayLoads:     foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_LOADS,
	foundrymodel.FoundryUsageDayQuestions: foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_QUESTIONS,
}

// foundryLimits are the fixed limits cfg and host hold every workspace to,
// each read where the check that enforces it reads it; 0 is no limit, so a
// client never reads model.NoCap.
func foundryLimits(cfg *config.Foundry, host config.Host) *foundryv1.FoundryLimits {
	return &foundryv1.FoundryLimits{
		LoadMaxUsdMicros:                 int64(math.Round(cfg.Graph.MaxJobUSD * 1e6)),
		QuestionMaxUsdMicros:             cfg.Ask.MaxMicros(),
		GranteeQuestionsMonthlyUsdMicros: int64(max(cfg.Ask.GranteeMonthlyMicros(), 0)),
		TextDocumentMaxBytes:             cfg.Documents.MaxBytes,
		TableDocumentMaxBytes:            cfg.Documents.MaxTableBytes,
		PdfDocumentMaxBytes:              cfg.Documents.MaxPDFBytes,
		PdfMaxPages:                      int32(cfg.Documents.Worker.MaxPages),
		UploadedDocuments:                int32(max(cfg.Documents.MaxPerWorkspace, 0)),
		DocumentSets:                     int32(max(host.Hold(maxDocumentSets), 0)),
		ConnectorSetDocuments:            int32(cfg.Documents.MaxPerStream),
		SyncedTableMaxRows:               cfg.Sync.MaxRowsPerTable,
		SyncedTableMaxBytes:              cfg.Sync.MaxTableBytes,
		SyncsRunning:                     int32(cfg.Sync.MaxRunningPerWorkspace),
		ApiSources:                       int32(cfg.Events.MaxSourcesPerWorkspace),
		ApiSourceTokens:                  int32(cfg.Events.MaxTokensPerSource),
		GenerationTables:                 int32(max(cfg.Ontology.MaxTables, 0)),
		GenerationsPerHour:               int32(max(cfg.Ontology.PerHour, 0)),
		LoadsKept:                        int32(cfg.Graph.RetainLoads),
		QuestionsPerHour:                 int32(max(cfg.Ask.PerHour, 0)),
		QuestionsRunning:                 int32(cfg.Ask.MaxRunning),
		GranteeQuestionsPerHour:          int32(max(cfg.Ask.GranteePerHour, 0)),
	}
}
