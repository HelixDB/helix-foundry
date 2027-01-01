package api

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/helixdb/helix-foundry/backend/config"
	foundryplan "github.com/helixdb/helix-foundry/backend/host/ports/plan"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// usageStore answers the month's sums and days for ws-1 and none for any other
// workspace, recording what each was asked; failing names the sum that
// fails.
type usageStore struct {
	foundrystore.Unimplemented
	loads     int64
	sources   int64
	questions foundrymodel.FoundryQuestionSpend
	assessed  int64
	advised   int64
	deep      foundrymodel.FoundryDeepReadSpend
	days      []foundrymodel.FoundryUsageDay
	failing   string
	asked     []string
}

func (s *usageStore) ask(sum, ws string, since time.Time) error {
	s.asked = append(s.asked, sum+" "+ws+" "+since.Format(time.RFC3339Nano))
	if s.failing == sum {
		return errors.New("database unavailable")
	}
	return nil
}

func (s *usageStore) SumFoundryGraphJobSpend(_ context.Context, ws string, since time.Time) (int64, error) {
	if ws != "ws-1" {
		return 0, s.ask("loads", ws, since)
	}
	return s.loads, s.ask("loads", ws, since)
}

func (s *usageStore) SumFoundryDocumentSetSpend(_ context.Context, ws, kind string, month time.Time) (int64, error) {
	if ws != "ws-1" || kind != foundrymodel.ConnectorKindEvents {
		return 0, s.ask("sources:"+kind, ws, month)
	}
	return s.sources, s.ask("sources:"+kind, ws, month)
}

func (s *usageStore) SumFoundryQuestionSpend(_ context.Context, ws string, since time.Time) (foundrymodel.FoundryQuestionSpend, error) {
	if ws != "ws-1" {
		return foundrymodel.FoundryQuestionSpend{}, s.ask("questions", ws, since)
	}
	return s.questions, s.ask("questions", ws, since)
}

func (s *usageStore) SumFoundryWorkflowAssessmentSpend(_ context.Context, ws string, since time.Time) (int64, error) {
	if ws != "ws-1" {
		return 0, s.ask("assessments", ws, since)
	}
	return s.assessed, s.ask("assessments", ws, since)
}

func (s *usageStore) SumFoundryReviewAdviceSpend(_ context.Context, ws string, month time.Time) (int64, error) {
	if ws != "ws-1" {
		return 0, s.ask("advice", ws, month)
	}
	return s.advised, s.ask("advice", ws, month)
}

func (s *usageStore) SumFoundryDeepReadSpend(_ context.Context, ws string, budget foundrymodel.FoundryDeepReadBudget) (foundrymodel.FoundryDeepReadSpend, error) {
	if ws != "ws-1" {
		return foundrymodel.FoundryDeepReadSpend{}, s.ask("deep", ws, budget.Since)
	}
	return s.deep, s.ask("deep", ws, budget.Since)
}

func (s *usageStore) ListFoundryUsageDays(_ context.Context, ws string, since time.Time) ([]foundrymodel.FoundryUsageDay, error) {
	if ws != "ws-1" {
		return nil, s.ask("days", ws, since)
	}
	return s.days, s.ask("days", ws, since)
}

// usageService has prod's caps: $50 of loads, $20 of API sources' work no
// person started, $15 of questions.
func usageService(store *usageStore) *Service {
	cfg := config.Defaults()
	cfg.Foundry.Graph.MaxJobUSD, cfg.Foundry.Graph.MonthlyUSD = 10, 50
	cfg.Foundry.Events.MaxSystemUSDPerWorkspaceMonth = 20
	cfg.Foundry.Ask.MonthlyUSD = 15
	cfg.Foundry.Workflows.Assess.MonthlyUSD = 5
	cfg.Foundry.Reviews.Advise.MonthlyUSD = 2
	return &Service{deps: &runtimeDeps{DB: store, Cfg: &cfg, Allowance: allowance.NewMeter(cfg.Billing, nil, nil)}}
}

func TestGetFoundryUsage(t *testing.T) {
	ctx := context.Background()
	monthOf := func(now time.Time) time.Time {
		now = now.UTC()
		return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
	entry := func(task foundryv1.FoundryUsageTask, spent, reserved, capMicros int64) string {
		return fmt.Sprintf("%s spent=%d reserved=%d cap=%d", task, spent, reserved, capMicros)
	}
	entries := func(u *foundryv1.FoundryUsage) []string {
		var out []string
		for _, e := range u.GetTasks() {
			if e.CapUsdMicros == nil {
				t.Fatalf("%s has no cap", e.GetTask())
			}
			out = append(out, entry(e.GetTask(), e.GetSpentUsdMicros(), e.GetReservedUsdMicros(), e.GetCapUsdMicros()))
		}
		return out
	}
	equal := func(t *testing.T, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %q, want %q", got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("got %q, want %q", got, want)
			}
		}
	}

	// Every task's month and cap, in the enum's order; the total counts
	// API sources once (inside loads) and leaves questions' reservations
	// out. Every sum reads the same UTC month, from its first instant.
	t.Run("reads each task's month with its cap", func(t *testing.T) {
		before := monthOf(time.Now())
		day := func(n int) time.Time { return before.AddDate(0, 0, n) }
		store := &usageStore{loads: 12_400_000, sources: 1_200_000, questions: foundrymodel.FoundryQuestionSpend{SpentMicros: 4_800_000, ReservedMicros: 500_000},
			assessed: 300_000, advised: 250_000, days: []foundrymodel.FoundryUsageDay{
				{Day: day(0), Task: foundrymodel.FoundryUsageDayLoads, USDMicros: 10_000_000},
				{Day: day(0), Task: foundrymodel.FoundryUsageDayQuestions, USDMicros: 800_000},
				{Day: day(2), Task: foundrymodel.FoundryUsageDayLoads, USDMicros: 2_400_000},
				{Day: day(2), Task: foundrymodel.FoundryUsageDayQuestions, USDMicros: 4_000_000},
			}}
		out, err := usageService(store).GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		u := out.GetUsage()
		start := u.GetMonthStart().AsTime()
		if !start.Equal(before) && !start.Equal(monthOf(time.Now())) {
			t.Fatalf("month_start = %v", start)
		}
		if !u.GetResetsAt().AsTime().Equal(start.AddDate(0, 1, 0)) || u.GetTotalUsdMicros() != 17_750_000 {
			t.Fatalf("usage = %+v", u)
		}
		equal(t, entries(u), []string{
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_LOADS, 12_400_000, 0, 50_000_000),
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_API_SOURCES, 1_200_000, 0, 20_000_000),
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_QUESTIONS, 4_800_000, 500_000, 15_000_000),
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS, 300_000, 0, 5_000_000),
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_REVIEW_ADVICE, 250_000, 0, 2_000_000),
		})
		// Loads' and questions' days, as the store gave them.
		var days []string
		for _, d := range u.GetDays() {
			days = append(days, fmt.Sprintf("%s %s %d", d.GetDay().AsTime().Format(time.DateOnly), d.GetTask(), d.GetSpentUsdMicros()))
		}
		equal(t, days, []string{
			day(0).Format(time.DateOnly) + " FOUNDRY_USAGE_TASK_LOADS 10000000",
			day(0).Format(time.DateOnly) + " FOUNDRY_USAGE_TASK_QUESTIONS 800000",
			day(2).Format(time.DateOnly) + " FOUNDRY_USAGE_TASK_LOADS 2400000",
			day(2).Format(time.DateOnly) + " FOUNDRY_USAGE_TASK_QUESTIONS 4000000",
		})
		since := start.Format(time.RFC3339Nano)
		equal(t, store.asked, []string{"loads ws-1 " + since, "sources:events ws-1 " + since, "questions ws-1 " + since, "assessments ws-1 " + since,
			"advice ws-1 " + since, "days ws-1 " + since})
	})

	// The fixed limits are the deployment's, each from where its check
	// reads it.
	t.Run("carries the deployment's fixed limits", func(t *testing.T) {
		svc := usageService(&usageStore{})
		svc.deps.Cfg.Foundry.Ontology.MaxTables = foundrymodel.NoCap
		out, err := svc.GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		cfg := svc.deps.Cfg.Foundry
		want := &foundryv1.FoundryLimits{
			LoadMaxUsdMicros: 10_000_000, QuestionMaxUsdMicros: cfg.Ask.MaxMicros(), GranteeQuestionsMonthlyUsdMicros: int64(cfg.Ask.GranteeMonthlyMicros()),
			TextDocumentMaxBytes: cfg.Documents.MaxBytes, TableDocumentMaxBytes: cfg.Documents.MaxTableBytes, PdfDocumentMaxBytes: cfg.Documents.MaxPDFBytes,
			PdfMaxPages: int32(cfg.Documents.Worker.MaxPages), UploadedDocuments: int32(cfg.Documents.MaxPerWorkspace), DocumentSets: 20,
			ConnectorSetDocuments: int32(cfg.Documents.MaxPerStream), SyncedTableMaxRows: cfg.Sync.MaxRowsPerTable, SyncedTableMaxBytes: cfg.Sync.MaxTableBytes,
			SyncsRunning: int32(cfg.Sync.MaxRunningPerWorkspace), ApiSources: int32(cfg.Events.MaxSourcesPerWorkspace),
			ApiSourceTokens: int32(cfg.Events.MaxTokensPerSource), GenerationTables: 0, GenerationsPerHour: int32(cfg.Ontology.PerHour),
			LoadsKept: int32(cfg.Graph.RetainLoads), QuestionsPerHour: int32(cfg.Ask.PerHour), QuestionsRunning: int32(cfg.Ask.MaxRunning),
			GranteeQuestionsPerHour: int32(cfg.Ask.GranteePerHour),
		}
		if !proto.Equal(out.GetLimits(), want) {
			t.Fatalf("limits = %v, want %v", out.GetLimits(), want)
		}
		// Defaults hold real limits: none reads as zero but the tables'.
		if want.UploadedDocuments == 0 || want.PdfMaxPages == 0 || want.LoadsKept == 0 || want.QuestionsPerHour == 0 || want.TextDocumentMaxBytes == 0 {
			t.Fatalf("a default limit is zero: %v", want)
		}
	})

	// A day of a task the API doesn't know fails the read: nothing is
	// guessed.
	t.Run("refuses a day of an unknown task", func(t *testing.T) {
		store := &usageStore{days: []foundrymodel.FoundryUsageDay{{Day: monthOf(time.Now()), Task: "advice", USDMicros: 1}}}
		if _, err := usageService(store).GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-1"}); status.Code(err) != codes.Internal {
			t.Fatalf("err = %v", err)
		}
	})

	// Deep reads count where they are on: their spend in the total, what
	// live ones hold back beside it.
	t.Run("counts deep reads where they are on", func(t *testing.T) {
		store := &usageStore{deep: foundrymodel.FoundryDeepReadSpend{SpentMicros: 700_000, ReservedMicros: 90_000}}
		svc := usageService(store)
		svc.deps.Cfg.Foundry.Documents.DeepRead.Enabled = true
		svc.deps.Cfg.Foundry.Documents.DeepRead.MonthlyUSD = 10
		out, err := svc.GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		u := out.GetUsage()
		if u.GetTotalUsdMicros() != 700_000 {
			t.Fatalf("total = %d", u.GetTotalUsdMicros())
		}
		got := entries(u)
		if want := entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_DEEP_READS, 700_000, 90_000, 10_000_000); got[len(got)-1] != want {
			t.Fatalf("entries = %q", got)
		}
	})

	// With no cap a task shows what it spent and no cap at all, and a limit
	// reads 0: never the -1 the configuration writes.
	t.Run("leaves out the caps an install doesn't have", func(t *testing.T) {
		svc := usageService(&usageStore{loads: 5_000_000})
		svc.deps.Cfg.Host.Local = true
		cfg := &svc.deps.Cfg.Foundry
		cfg.Graph.MonthlyUSD, cfg.Ask.MonthlyUSD, cfg.Workflows.Assess.MonthlyUSD, cfg.Reviews.Advise.MonthlyUSD = -1, -1, -1, -1
		cfg.Documents.DeepRead.Enabled, cfg.Documents.DeepRead.MonthlyUSD = true, -1
		cfg.Ask.GranteeMonthlyUSD, cfg.Ask.PerHour, cfg.Ask.GranteePerHour = -1, foundrymodel.NoCap, foundrymodel.NoCap
		cfg.Documents.MaxPerWorkspace, cfg.Ontology.PerHour, cfg.Ontology.MaxTables = foundrymodel.NoCap, foundrymodel.NoCap, foundrymodel.NoCap
		out, err := svc.GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.GetUsage().GetTasks()) != 6 || out.GetUsage().GetTasks()[0].GetSpentUsdMicros() != 5_000_000 {
			t.Fatalf("tasks = %v", out.GetUsage().GetTasks())
		}
		for _, e := range out.GetUsage().GetTasks() {
			// API sources share a set allowance, which isn't a cap to lift.
			if capped := e.GetTask() == foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_API_SOURCES; (e.CapUsdMicros != nil) != capped {
				t.Fatalf("%s cap = %v", e.GetTask(), e.CapUsdMicros)
			}
		}
		if l := out.GetLimits(); l.GetGranteeQuestionsMonthlyUsdMicros() != 0 || l.GetQuestionsPerHour() != 0 || l.GetGranteeQuestionsPerHour() != 0 ||
			l.GetUploadedDocuments() != 0 || l.GetDocumentSets() != 0 || l.GetGenerationsPerHour() != 0 || l.GetGenerationTables() != 0 {
			t.Fatalf("limits = %v", l)
		}
	})

	// A month with no spend reads as zero everywhere, caps still set.
	t.Run("reads an empty month", func(t *testing.T) {
		out, err := usageService(&usageStore{}).GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-1"})
		if err != nil {
			t.Fatal(err)
		}
		if out.GetUsage().GetTotalUsdMicros() != 0 || len(out.GetUsage().GetDays()) != 0 {
			t.Fatalf("usage = %v", out.GetUsage())
		}
		equal(t, entries(out.GetUsage()), []string{
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_LOADS, 0, 0, 50_000_000),
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_API_SOURCES, 0, 0, 20_000_000),
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_QUESTIONS, 0, 0, 15_000_000),
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS, 0, 0, 5_000_000),
			entry(foundryv1.FoundryUsageTask_FOUNDRY_USAGE_TASK_REVIEW_ADVICE, 0, 0, 2_000_000),
		})
	})

	// Each sum is asked of the request's workspace only.
	t.Run("reads only the asked workspace", func(t *testing.T) {
		store := &usageStore{loads: 12_400_000, sources: 1_200_000, questions: foundrymodel.FoundryQuestionSpend{SpentMicros: 4_800_000}}
		out, err := usageService(store).GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-2"})
		if err != nil || out.GetUsage().GetTotalUsdMicros() != 0 {
			t.Fatalf("usage = (%+v, %v)", out, err)
		}
		since := out.GetUsage().GetMonthStart().AsTime().Format(time.RFC3339Nano)
		equal(t, store.asked, []string{"loads ws-2 " + since, "sources:events ws-2 " + since, "questions ws-2 " + since, "assessments ws-2 " + since,
			"advice ws-2 " + since, "days ws-2 " + since})
	})

	t.Run("needs a workspace", func(t *testing.T) {
		store := &usageStore{}
		_, err := usageService(store).GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{})
		if status.Code(err) != codes.InvalidArgument || len(store.asked) != 0 {
			t.Fatalf("err = %v, asked %q", err, store.asked)
		}
	})

	// A sum that fails fails the read, saying which; nothing is guessed.
	t.Run("fails with the sum that failed", func(t *testing.T) {
		for _, sum := range []string{"loads", "sources:events", "questions", "assessments", "advice", "days"} {
			_, err := usageService(&usageStore{failing: sum}).GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-1"})
			if status.Code(err) != codes.Internal {
				t.Fatalf("%s: err = %v", sum, err)
			}
		}
	})
}

// aiSums is a ledger that holds what each kind of work spent; err fails
// reading it.
type aiSums struct {
	allowance.Ledger
	spent map[foundrymodel.AIWork]int64
	err   error
}

func (s aiSums) SumFoundryAISpend(context.Context, string, time.Time) (map[foundrymodel.AIWork]foundrymodel.AISpent, error) {
	out := map[foundrymodel.AIWork]foundrymodel.AISpent{}
	for work, micros := range s.spent {
		// A running attempt counts for what it holds, which moves no bar.
		out[work] = foundrymodel.AISpent{Micros: micros, CountedMicros: micros + 400_000}
	}
	return out, s.err
}

// A workspace's usage says how much of the AI its plan includes it has used,
// what used it and when it starts over, as shares alone.
func TestUsageSaysHowMuchAIIsUsed(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	end := now.Add(48 * time.Hour).UTC().Truncate(time.Second)
	pro := &foundryplan.Plan{Code: "pro", DisplayName: "Pro", AutumnPlanID: "foundry-pro", Rank: 1, AIAllowanceMicros: 1_000_000}
	free := &foundryplan.Plan{Code: "free", DisplayName: "Free", AIAllowanceMicros: 1_000_000}
	paid := foundryplan.Status{Plan: pro, State: foundryplan.Paid{Start: now.Add(-time.Hour), End: end}}
	billing := allowancetest.Billing()
	billing.TrialAIAllowanceUSD = 2
	// usageOf is the usage of a workspace whose plan plans reads, that spent
	// sums, its setting key, or the default's with none.
	usageOf := func(billing config.Billing, plans *stubFoundryPlans, sums aiSums, key *onOwnKey) (*foundryv1.FoundryUsageResponse, error) {
		svc := usageService(&usageStore{})
		cfg := *svc.deps.Cfg
		cfg.Billing = billing
		svc.deps.Cfg, svc.deps.AIPlans = &cfg, ai.NewPlans(plans)
		svc.deps.AI, svc.deps.Allowance = hostedAI(t), allowance.NewMeter(billing, sums, svc.deps.AIPlans)
		svc.deps.DB = onOwnKey{Store: svc.deps.DB, err: foundrystore.ErrNotFound}
		if key != nil {
			svc.deps.DB = onOwnKey{Store: &usageStore{}, key: key.key, err: key.err}
		}
		return svc.GetFoundryUsage(ctx, &foundryv1.GetFoundryUsageRequest{WorkspaceId: "ws-1"})
	}
	read := func(t *testing.T, billing config.Billing, current foundryplan.Status, sums aiSums, key *onOwnKey) (*foundryv1.FoundryAIAllowance, error) {
		t.Helper()
		out, err := usageOf(billing, &stubFoundryPlans{status: current}, sums, key)
		if out.GetAiUnread() {
			t.Error("a plan that reads is no unread one")
		}
		return out.GetAi(), err
	}
	must := func(t *testing.T, current foundryplan.Status, spent map[foundrymodel.AIWork]int64) *foundryv1.FoundryAIAllowance {
		t.Helper()
		out, err := read(t, billing, current, aiSums{spent: spent}, nil)
		if err != nil || out == nil {
			t.Fatalf("ai = (%v, %v)", out, err)
		}
		return out
	}
	share := func(work foundryv1.FoundryAIWork, permille int32) *foundryv1.FoundryAIShare {
		return &foundryv1.FoundryAIShare{Work: work, UsedPermille: permille}
	}

	// Each kind of the ledger's work is in the one row a person knows it by.
	t.Run("folds the work into its rows", func(t *testing.T) {
		got := must(t, paid, map[foundrymodel.AIWork]int64{
			foundrymodel.AIWorkLoad: 250_000, foundrymodel.AIWorkDocumentRead: 50_000,
			foundrymodel.AIWorkQuestion: 200_000, foundrymodel.AIWorkReviewAdvice: 0,
			foundrymodel.AIWorkFounder: 60_000, foundrymodel.AIWorkChatTitle: 10_000, foundrymodel.AIWorkSuggestions: 10_000, foundrymodel.AIWorkResearch: 10_000,
			foundrymodel.AIWorkDraft: 50_000, foundrymodel.AIWorkDraftTitle: 10_000, foundrymodel.AIWorkPlanAdvice: 10_000,
			foundrymodel.AIWorkAgentStep: 30_000, foundrymodel.AIWorkAgentQuestion: 20_000, foundrymodel.AIWorkAssessment: 400,
		})
		want := &foundryv1.FoundryAIAllowance{UsedPermille: 710, ResetsAt: timestamppb.New(end), Period: foundryv1.FoundryAIPeriod_FOUNDRY_AI_PERIOD_BILLING,
			Shares: []*foundryv1.FoundryAIShare{
				// The thousandth that rounding down leaves is the largest's.
				share(foundryv1.FoundryAIWork_FOUNDRY_AI_WORK_LOADS, 300), share(foundryv1.FoundryAIWork_FOUNDRY_AI_WORK_QUESTIONS, 200),
				share(foundryv1.FoundryAIWork_FOUNDRY_AI_WORK_FOUNDER, 90), share(foundryv1.FoundryAIWork_FOUNDRY_AI_WORK_DRAFTS, 70),
				share(foundryv1.FoundryAIWork_FOUNDRY_AI_WORK_AGENTS, 50), share(foundryv1.FoundryAIWork_FOUNDRY_AI_WORK_CHECKS, 0),
			}}
		if !proto.Equal(got, want) {
			t.Fatalf("ai = %v\nwant %v", got, want)
		}
	})

	// A kind of work nobody gave a row fails the read: nothing is guessed.
	t.Run("knows every kind of work", func(t *testing.T) {
		for _, work := range []foundrymodel.AIWork{foundrymodel.AIWorkQuestion, foundrymodel.AIWorkAgentQuestion, foundrymodel.AIWorkFounder,
			foundrymodel.AIWorkAgentStep, foundrymodel.AIWorkChatTitle, foundrymodel.AIWorkSuggestions, foundrymodel.AIWorkResearch, foundrymodel.AIWorkLoad,
			foundrymodel.AIWorkDocumentRead, foundrymodel.AIWorkDraft, foundrymodel.AIWorkDraftTitle, foundrymodel.AIWorkPlanAdvice,
			foundrymodel.AIWorkAssessment, foundrymodel.AIWorkReviewAdvice} {
			if got := must(t, paid, map[foundrymodel.AIWork]int64{work: 500_000}).GetShares(); len(got) != 1 || got[0].GetUsedPermille() != 500 {
				t.Errorf("%s = %v", work, got)
			}
		}
		if _, err := read(t, billing, paid, aiSums{spent: map[foundrymodel.AIWork]int64{"dreams": 1}}, nil); status.Code(err) != codes.Internal {
			t.Errorf("unknown work: %v", err)
		}
	})

	// Whatever was spent, the shares add up to the bar in order, and the bar
	// is full only once the allowance is used up, and never past full.
	t.Run("adds up", func(t *testing.T) {
		works := []foundrymodel.AIWork{foundrymodel.AIWorkLoad, foundrymodel.AIWorkQuestion, foundrymodel.AIWorkFounder, foundrymodel.AIWorkDraft,
			foundrymodel.AIWorkAgentStep, foundrymodel.AIWorkAssessment}
		random := rand.New(rand.NewPCG(1, 2))
		for range 2_000 {
			spent, total := map[foundrymodel.AIWork]int64{}, int64(0)
			for _, work := range works[:random.IntN(len(works)+1)] {
				micros := random.Int64N(1 + random.Int64N(600_000))
				spent[work], total = micros, total+micros
			}
			got := must(t, paid, spent)
			sum, last := int32(0), int32(1000)
			for _, s := range got.GetShares() {
				if s.GetUsedPermille() > last || s.GetUsedPermille() < 0 {
					t.Fatalf("%v: out of order in %v", spent, got)
				}
				sum, last = sum+s.GetUsedPermille(), s.GetUsedPermille()
			}
			if sum != got.GetUsedPermille() || got.GetUsedUp() != (total >= 1_000_000) || got.GetUsedUp() != (got.GetUsedPermille() == 1000) {
				t.Fatalf("%v: %v", spent, got)
			}
		}
	})
	t.Run("is never more than full", func(t *testing.T) {
		got := must(t, paid, map[foundrymodel.AIWork]int64{foundrymodel.AIWorkLoad: 7_000_000, foundrymodel.AIWorkQuestion: 3_000_000})
		if got.GetUsedPermille() != 1000 || !got.GetUsedUp() || got.GetShares()[0].GetUsedPermille() != 700 || got.GetShares()[1].GetUsedPermille() != 300 {
			t.Fatalf("ai = %v", got)
		}
		if got := must(t, paid, map[foundrymodel.AIWork]int64{foundrymodel.AIWorkLoad: 999_999}); got.GetUsedPermille() != 999 || got.GetUsedUp() {
			t.Fatalf("a millionth short = %v", got)
		}
	})

	// The period is the plan's state; nothing says when a trial's starts over.
	t.Run("says what it lasts", func(t *testing.T) {
		trial := foundryplan.Trialing{Start: now.Add(-time.Hour), End: end}
		for name, c := range map[string]struct {
			state    foundryplan.State
			period   foundryv1.FoundryAIPeriod
			permille int32
			resets   bool
		}{
			"a trial":              {trial, foundryv1.FoundryAIPeriod_FOUNDRY_AI_PERIOD_TRIAL, 250, false},
			"a plan paid for":      {paid.State, foundryv1.FoundryAIPeriod_FOUNDRY_AI_PERIOD_BILLING, 500, true},
			"one ending unrenewed": {foundryplan.Paid{Start: now.Add(-time.Hour), End: end, Cancelling: true}, foundryv1.FoundryAIPeriod_FOUNDRY_AI_PERIOD_BILLING, 500, false},
			"the plan nobody buys": {foundryplan.Included{}, foundryv1.FoundryAIPeriod_FOUNDRY_AI_PERIOD_MONTH, 500, true},
			"a trial that is over": {foundryplan.Ended{Start: now.Add(-time.Hour), End: now, Why: foundryplan.TrialOver{}}, foundryv1.FoundryAIPeriod_FOUNDRY_AI_PERIOD_TRIAL, 250, false},
			"a plan that is over":  {foundryplan.Ended{Start: now.Add(-time.Hour), End: now, Why: foundryplan.PaidOver{}}, foundryv1.FoundryAIPeriod_FOUNDRY_AI_PERIOD_BILLING, 500, false},
		} {
			got := must(t, foundryplan.Status{Plan: pro, State: c.state}, map[foundrymodel.AIWork]int64{foundrymodel.AIWorkLoad: 500_000})
			if got.GetPeriod() != c.period || got.GetUsedPermille() != c.permille || (got.GetResetsAt() != nil) != c.resets {
				t.Errorf("%s = %v", name, got)
			}
		}
	})

	// A workspace refused a trial never had any AI to have used: 100% of
	// nothing would be a bar that means nothing.
	t.Run("says nothing of AI it was never given", func(t *testing.T) {
		never := foundryplan.Status{Plan: pro, State: foundryplan.Ended{Start: now, End: now, Why: foundryplan.PersonHadTrial{}}}
		if got, err := read(t, billing, never, aiSums{}, nil); err != nil || got != nil {
			t.Errorf("ai = (%v, %v)", got, err)
		}
	})

	// A plan that can't be read stops nothing and has no bar, which is said
	// apart from a deployment where nothing limits it.
	t.Run("says when it can't be read", func(t *testing.T) {
		later := billing
		later.AllowanceFrom = now.Add(time.Hour)
		for name, c := range map[string]struct {
			billing config.Billing
			unread  bool
		}{"once it decides": {billing, true}, "before the day": {later, false}} {
			got, err := usageOf(c.billing, &stubFoundryPlans{err: errors.New("the billing provider is away")}, aiSums{}, nil)
			if err != nil || got.GetAi() != nil || got.GetAiUnread() != c.unread {
				t.Errorf("%s = (%v, %v)", name, got, err)
			}
		}
	})

	t.Run("says whose key new work runs on", func(t *testing.T) {
		half := aiSums{spent: map[foundrymodel.AIWork]int64{foundrymodel.AIWorkLoad: 500_000}}
		for name, c := range map[string]struct {
			current foundryplan.Status
			key     *onOwnKey
			own     bool
		}{
			"Helix's":                     {paid, nil, false},
			"its own":                     {paid, &onOwnKey{key: savedClaude(t, aiKeyring(t), "cfg-1", ownKey)}, true},
			"its own, paused off a plan":  {foundryplan.Status{Plan: free, State: foundryplan.Included{}}, &onOwnKey{key: savedClaude(t, aiKeyring(t), "cfg-1", ownKey)}, false},
			"its own, settings no reader": {paid, &onOwnKey{key: &foundrymodel.FoundryAIConfig{ID: "cfg-1", Settings: []byte("{")}}, false},
		} {
			if got, err := read(t, billing, c.current, half, c.key); err != nil || got == nil || got.GetOwnKey() != c.own {
				t.Errorf("%s = (%v, %v)", name, got, err)
			}
		}
		if _, err := read(t, billing, paid, half, &onOwnKey{err: errors.New("mysql is away")}); status.Code(err) != codes.Internal {
			t.Errorf("unread: %v", err)
		}
	})

	t.Run("says nothing where nothing limits it", func(t *testing.T) {
		later, install := billing, allowancetest.Billing()
		later.AllowanceFrom = now.Add(time.Hour)
		install.Plans[1].AutumnPlanID = ""
		for name, b := range map[string]config.Billing{"before the day": later, "on an install": install} {
			if got, err := read(t, b, paid, aiSums{err: errors.New("never read")}, nil); err != nil || got != nil {
				t.Errorf("%s = (%v, %v)", name, got, err)
			}
		}
	})
	t.Run("fails when what was spent can't be read", func(t *testing.T) {
		if _, err := read(t, billing, paid, aiSums{err: errors.New("mysql is away")}, nil); status.Code(err) != codes.Internal {
			t.Errorf("err = %v", err)
		}
	})
}
