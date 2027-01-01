package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/agent/llm"
	"github.com/helixdb/helix-foundry/backend/data/document/read"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// A deep read reads a scanned PDF (its standard read found no text) with
// the workspace's own extraction model, one call a page (read.DeepPDFs),
// when an owner or admin asks: never on its own, as every page costs. It is
// priced from the model's row: a page sends read.PageInputTokens and
// writes read.TypicalPageOutputTokens, at worst
// foundry.documents.deep_read.max_page_output_tokens, which is what the
// month's budget holds back while it runs.

// deepReadPlan is what a deep read of a workspace's PDF would run on and
// cost, or why it can't.
type deepReadPlan struct {
	unavailable foundryv1.FoundryDeepReadUnavailable
	detail      string
	model       string
	budget      foundrymodel.FoundryDeepReadBudget
	typicalPage int64
}

// deepReadPlanOf reads the workspace's AI setting, with no key opened, and
// prices a page on its extraction model: NO_MODEL where the setting can't
// run now, PROVIDER where its wire takes no pictures.
func (s *Service) deepReadPlanOf(ctx context.Context, workspaceID string) (deepReadPlan, error) {
	now := time.Now().UTC()
	cfg := s.deps.Cfg.FoundryAt(now).Documents
	plan := deepReadPlan{budget: foundrymodel.FoundryDeepReadBudget{
		Since: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), CapMicros: cfg.DeepRead.MonthlyMicros(),
		MaxPages: cfg.Worker.MaxPages,
	}}
	if !cfg.DeepRead.Enabled {
		plan.unavailable = foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_DISABLED
		return plan, nil
	}
	if s.deps.AI == nil {
		plan.unavailable, plan.detail = foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_NO_MODEL, "no AI is set up here"
		return plan, nil
	}
	resolved, err := (&ai.Resolver{DB: s.deps.DB, Deployment: s.deps.AI, Plans: s.deps.AIPlans}).Choice(ctx, workspaceID)
	if err != nil {
		if failure := ai.ResolveFailure(err); failure.Permanent {
			plan.unavailable, plan.detail = foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_NO_MODEL, failure.Message
			return plan, nil
		}
		return plan, status.Errorf(codes.Unavailable, "read the AI setting: %v", err)
	}
	kind := resolved.Settings.Provider.Kind()
	if !llm.TakesImages(kind) {
		plan.unavailable = foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_PROVIDER
		return plan, nil
	}
	var extract ai.Model
	for _, m := range resolved.Settings.Models.Each() {
		if m.Role == ai.RoleExtract {
			extract = m.Model
		}
	}
	binding, err := llm.NewFor(resolved, s.deps.AI.Catalog, ai.RoleExtract)
	if err != nil {
		plan.unavailable, plan.detail = foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_NO_MODEL, err.Error()
		return plan, nil
	}
	plan.model = extract.Name
	plan.typicalPage = binding.Pricer.Micros(llm.Usage{In: read.PageInputTokens, Out: read.TypicalPageOutputTokens})
	plan.budget.WorstPageMicros = binding.Pricer.Micros(llm.Usage{In: read.PageInputTokens, Out: int64(binding.Room(cfg.DeepRead.MaxPageOutputTokens))})
	return plan, nil
}

// deepReadScanned reports a PDF a deep read may read: a scan, by its
// standard read, or one already deep-read (only a scan is).
func deepReadScanned(doc *foundrymodel.FoundryDocument) bool {
	return doc.Status == foundrymodel.FoundryDocumentUploaded && doc.Read != nil &&
		(doc.Read.Scanned() || doc.Read.Mode == foundrymodel.FoundryFileReadDeep)
}

// GetFoundryDeepReadQuote says whether the document may be read with AI
// now and what it would cost. Authz has checked the caller may read the
// workspace's documents.
func (s *Service) GetFoundryDeepReadQuote(ctx context.Context, req *foundryv1.GetFoundryDeepReadQuoteRequest) (*foundryv1.GetFoundryDeepReadQuoteResponse, error) {
	doc, err := s.foundryDocument(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	plan, err := s.deepReadPlanOf(ctx, doc.WorkspaceID)
	if err != nil {
		return nil, err
	}
	quote := &foundryv1.FoundryDeepReadQuote{Unavailable: plan.unavailable, Detail: plan.detail, Model: plan.model}
	if doc.Read != nil && doc.Read.Mode == foundrymodel.FoundryFileReadDeep {
		quote.Existing = foundryFileReadStateToProto[doc.ReadState()]
	}
	pages := plan.budget.MaxPages
	if doc.Read != nil && doc.Read.PageCount != nil {
		pages = *doc.Read.PageCount
		quote.Pages = int32(pages)
	}
	if plan.unavailable == foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_UNSPECIFIED && !deepReadScanned(doc) {
		quote.Unavailable = foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_NOT_SCANNED
	}
	if plan.model != "" {
		spend, err := s.deps.DB.SumFoundryDeepReadSpend(ctx, doc.WorkspaceID, plan.budget)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "sum deep reads: %v", err)
		}
		quote.EstimateUsdMicros = int64(pages) * plan.typicalPage
		quote.MaxUsdMicros = int64(pages) * plan.budget.WorstPageMicros
		left := max(plan.budget.CapMicros.Left(spend.SpentMicros+spend.ReservedMicros), 0)
		// With no cap no month's budget binds it, so the quote names none left.
		if plan.budget.CapMicros != foundrymodel.NoCap {
			quote.MonthLeftUsdMicros = &left
		}
		if quote.Unavailable == foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_UNSPECIFIED &&
			quote.MaxUsdMicros > left {
			quote.Unavailable = foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_BUDGET
		}
	}
	live := quote.Existing == foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READING ||
		quote.Existing == foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READY
	quote.Available = quote.Unavailable == foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_UNSPECIFIED && !live
	return &foundryv1.GetFoundryDeepReadQuoteResponse{Quote: quote}, nil
}

// StartFoundryDeepRead queues the document's deep read, requested by the
// caller, within the month's budget where there is one
// (FOUNDRY_DEEP_READ_BUDGET) and the AI its plan includes
// (FOUNDRY_AI_ALLOWANCE_USED); one queued,
// running or read already is the answer as it is. Refused: deep reads off
// or the document no scan (FOUNDRY_DEEP_READ_UNAVAILABLE), and no model
// that reads pictures (the same, saying why). Authz has checked the caller
// may manage the workspace's documents.
func (s *Service) StartFoundryDeepRead(ctx context.Context, req *foundryv1.StartFoundryDeepReadRequest) (*foundryv1.FoundryDocumentResponse, error) {
	doc, err := s.foundryDocument(ctx, req.GetWorkspaceId(), req.GetId())
	if err != nil {
		return nil, err
	}
	userID := actor(ctx).UserID
	if userID == "" {
		return nil, status.Error(codes.PermissionDenied, "only a person asks for a deep read")
	}
	plan, err := s.deepReadPlanOf(ctx, doc.WorkspaceID)
	if err != nil {
		return nil, err
	}
	unavailable := func(msg string) error {
		return foundryPrecondition(doc.WorkspaceID, "FOUNDRY_DEEP_READ_UNAVAILABLE", msg)
	}
	switch plan.unavailable {
	case foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_UNSPECIFIED:
	case foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_DISABLED:
		return nil, unavailable("reading PDFs with AI is off here")
	case foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_PROVIDER:
		return nil, unavailable("the workspace's AI provider can't read pictures here; choose Claude, OpenAI, Azure OpenAI or Amazon Bedrock in Settings › AI models")
	default:
		return nil, unavailable(fmt.Sprintf("no model can read it: %s", plan.detail))
	}
	if doc.Read == nil || doc.Read.Mode != foundrymodel.FoundryFileReadDeep || doc.Read.Status == foundrymodel.FoundryFileReadFailed {
		if err := s.requireAllowance(ctx, doc.WorkspaceID); err != nil {
			return nil, err
		}
	}
	read, err := s.deps.DB.RequestFoundryDeepRead(ctx, doc.WorkspaceID, doc.ID, userID, plan.budget)
	switch {
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, status.Error(codes.NotFound, "document not found")
	case errors.Is(err, foundrystore.ErrNotScanned):
		return nil, unavailable("only a scanned PDF, one whose text couldn't be read, is read with AI")
	case errors.Is(err, foundrystore.ErrLimitExceeded):
		return nil, foundryPrecondition(doc.WorkspaceID, "FOUNDRY_DEEP_READ_BUDGET",
			"this month's budget for reading PDFs with AI has too little left for this one; it starts again on the 1st")
	case err != nil:
		return nil, status.Errorf(codes.Internal, "queue deep read: %v", err)
	}
	return &foundryv1.FoundryDocumentResponse{Document: foundryDocumentProto(read, nil)}, nil
}
