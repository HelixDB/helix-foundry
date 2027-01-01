package api

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/host/ports"
	foundryv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/helix/foundry/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	foundrymodel "github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// deepReadStore holds one PDF of ws-1 and the month's deep read spend,
// recording the deep reads asked for.
type deepReadStore struct {
	foundrystore.Unimplemented
	doc       *foundrymodel.FoundryDocument
	spend     foundrymodel.FoundryDeepReadSpend
	requested []foundrymodel.FoundryDeepReadBudget
	refuse    error
}

func (s *deepReadStore) GetActiveFoundryAIConfig(context.Context, string) (*foundrymodel.FoundryAIConfig, error) {
	return nil, foundrystore.ErrNotFound
}

func (s *deepReadStore) GetFoundryDocument(_ context.Context, ws, id string) (*foundrymodel.FoundryDocument, error) {
	if ws != "ws-1" || id != s.doc.ID {
		return nil, foundrystore.ErrNotFound
	}
	return s.doc, nil
}

func (s *deepReadStore) SumFoundryDeepReadSpend(context.Context, string, foundrymodel.FoundryDeepReadBudget) (foundrymodel.FoundryDeepReadSpend, error) {
	return s.spend, nil
}

func (s *deepReadStore) RequestFoundryDeepRead(_ context.Context, _, _, userID string, budget foundrymodel.FoundryDeepReadBudget) (*foundrymodel.FoundryDocument, error) {
	if s.refuse != nil {
		return nil, s.refuse
	}
	s.requested = append(s.requested, budget)
	pages := 4
	s.doc.Read = &foundrymodel.FoundryFileRead{Mode: foundrymodel.FoundryFileReadDeep, Status: foundrymodel.FoundryFileReadQueued,
		PageCount: &pages, RequestedByUserID: &userID}
	return s.doc, nil
}

// scannedDoc is a PDF of 4 pages whose standard read found it a scan.
func scannedDoc() *foundrymodel.FoundryDocument {
	pages := 4
	return &foundrymodel.FoundryDocument{ID: "doc-1", WorkspaceID: "ws-1", MediaType: foundrymodel.FoundryMediaPDF, Status: foundrymodel.FoundryDocumentUploaded,
		Read: &foundrymodel.FoundryFileRead{Mode: foundrymodel.FoundryFileReadStandard, Status: foundrymodel.FoundryFileReadFailed, PageCount: &pages,
			Error: &foundrymodel.FoundryFileReadError{Code: foundrymodel.FoundryFileReadUnsupported, Message: foundrymodel.FoundryScannedPDF}}}
}

// deepReadService is hosted Foundry with deep reads on and $10 a month,
// Helix's Claude the workspace's model (its extraction model, Haiku).
func deepReadService(t *testing.T, store *deepReadStore) *Service {
	cfg := aiConfig(modeCloud, false)
	cfg.Foundry.Documents.DeepRead.Enabled = true
	cfg.Foundry.Documents.DeepRead.MonthlyUSD = 10
	return &Service{deps: &runtimeDeps{Cfg: cfg, DB: store, AI: hostedAI(t), Allowance: (&allowancetest.Ledger{}).Meter()}}
}

func TestFoundryDeepReadQuote(t *testing.T) {
	ctx := context.Background()
	quote := func(s *Service) *foundryv1.FoundryDeepReadQuote {
		t.Helper()
		out, err := s.GetFoundryDeepReadQuote(ctx, &foundryv1.GetFoundryDeepReadQuoteRequest{WorkspaceId: "ws-1", Id: "doc-1"})
		if err != nil {
			t.Fatal(err)
		}
		return out.GetQuote()
	}

	t.Run("prices a scan's pages on the extraction model", func(t *testing.T) {
		q := quote(deepReadService(t, &deepReadStore{doc: scannedDoc()}))
		if !q.GetAvailable() || q.GetPages() != 4 || q.GetModel() != "claude-haiku-5-5" {
			t.Fatalf("quote = %v", q)
		}
		if q.GetEstimateUsdMicros() <= 0 || q.GetMaxUsdMicros() <= q.GetEstimateUsdMicros() || q.GetMonthLeftUsdMicros() != 10_000_000 || q.GetUnmetered() {
			t.Fatalf("quote = %v", q)
		}
	})
	t.Run("says the month has too little left", func(t *testing.T) {
		q := quote(deepReadService(t, &deepReadStore{doc: scannedDoc(), spend: foundrymodel.FoundryDeepReadSpend{SpentMicros: 9_995_000}}))
		if q.GetAvailable() || q.GetUnavailable() != foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_BUDGET || q.GetMonthLeftUsdMicros() != 5_000 {
			t.Fatalf("quote = %v", q)
		}
	})
	t.Run("says nothing is left, not that no budget binds, once the month is spent", func(t *testing.T) {
		q := quote(deepReadService(t, &deepReadStore{doc: scannedDoc(), spend: foundrymodel.FoundryDeepReadSpend{SpentMicros: 11_000_000}}))
		if q.GetUnavailable() != foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_BUDGET || q.GetMonthLeftUsdMicros() != 0 || q.GetUnmetered() {
			t.Fatalf("quote = %v", q)
		}
	})
	t.Run("has no month's end with no cap", func(t *testing.T) {
		s := deepReadService(t, &deepReadStore{doc: scannedDoc(), spend: foundrymodel.FoundryDeepReadSpend{SpentMicros: 1_000_000_000_000}})
		s.deps.Cfg.Foundry.Documents.DeepRead.MonthlyUSD = -1
		if q := quote(s); !q.GetAvailable() || !q.GetUnmetered() || q.GetMonthLeftUsdMicros() != 0 {
			t.Fatalf("quote = %v", q)
		}
	})
	t.Run("offers none for a PDF that read", func(t *testing.T) {
		doc := scannedDoc()
		doc.Read.Status, doc.Read.Error = foundrymodel.FoundryFileReadSucceeded, nil
		if q := quote(deepReadService(t, &deepReadStore{doc: doc})); q.GetUnavailable() != foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_NOT_SCANNED {
			t.Fatalf("quote = %v", q)
		}
	})
	t.Run("offers none again while one is read", func(t *testing.T) {
		doc := scannedDoc()
		doc.Read.Mode, doc.Read.Status, doc.Read.Error = foundrymodel.FoundryFileReadDeep, foundrymodel.FoundryFileReadRunning, nil
		q := quote(deepReadService(t, &deepReadStore{doc: doc}))
		if q.GetAvailable() || q.GetExisting() != foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READING {
			t.Fatalf("quote = %v", q)
		}
	})
	t.Run("says why where deep reads are off or no model reads pictures", func(t *testing.T) {
		s := deepReadService(t, &deepReadStore{doc: scannedDoc()})
		s.deps.Cfg.Foundry.Documents.DeepRead.Enabled = false
		if q := quote(s); q.GetUnavailable() != foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_DISABLED || q.GetMaxUsdMicros() != 0 {
			t.Fatalf("quote = %v", q)
		}
		s = deepReadService(t, &deepReadStore{doc: scannedDoc()})
		s.deps.AI = deployment(t, aiConfig(modeLocal, true))
		if q := quote(s); q.GetUnavailable() != foundryv1.FoundryDeepReadUnavailable_FOUNDRY_DEEP_READ_UNAVAILABLE_NO_MODEL || q.GetDetail() == "" {
			t.Fatalf("quote = %v", q)
		}
	})
}

func TestStartFoundryDeepRead(t *testing.T) {
	ada := ports.WithActor(context.Background(), ports.Actor{UserID: "user-ada"})
	start := func(s *Service, ctx context.Context) (*foundryv1.FoundryDocumentResponse, error) {
		return s.StartFoundryDeepRead(ctx, &foundryv1.StartFoundryDeepReadRequest{WorkspaceId: "ws-1", Id: "doc-1"})
	}

	t.Run("queues a scan's deep read within the month's budget", func(t *testing.T) {
		store := &deepReadStore{doc: scannedDoc()}
		out, err := start(deepReadService(t, store), ada)
		if err != nil {
			t.Fatal(err)
		}
		if out.GetDocument().GetRead().GetMode() != foundryv1.FoundryFileReadMode_FOUNDRY_FILE_READ_MODE_DEEP ||
			out.GetDocument().GetRead().GetState() != foundryv1.FoundryFileReadState_FOUNDRY_FILE_READ_STATE_READING {
			t.Fatalf("document = %v", out.GetDocument())
		}
		if len(store.requested) != 1 || store.requested[0].CapMicros != 10_000_000 || store.requested[0].WorstPageMicros <= 0 ||
			store.requested[0].MaxPages != 150 {
			t.Fatalf("requested = %+v", store.requested)
		}
	})
	t.Run("refuses as the store does", func(t *testing.T) {
		for _, tc := range []struct {
			err    error
			code   codes.Code
			reason string
		}{
			{foundrystore.ErrLimitExceeded, codes.FailedPrecondition, "FOUNDRY_DEEP_READ_BUDGET"},
			{foundrystore.ErrNotScanned, codes.FailedPrecondition, "FOUNDRY_DEEP_READ_UNAVAILABLE"},
			{foundrystore.ErrNotFound, codes.NotFound, ""},
		} {
			_, err := start(deepReadService(t, &deepReadStore{doc: scannedDoc(), refuse: tc.err}), ada)
			if status.Code(err) != tc.code || reasonOf(err) != tc.reason {
				t.Fatalf("%v: err = %v", tc.err, err)
			}
		}
	})
	t.Run("refuses where deep reads are off, and anyone but a person", func(t *testing.T) {
		store := &deepReadStore{doc: scannedDoc()}
		s := deepReadService(t, store)
		s.deps.Cfg.Foundry.Documents.DeepRead.Enabled = false
		if _, err := start(s, ada); reasonOf(err) != "FOUNDRY_DEEP_READ_UNAVAILABLE" {
			t.Fatalf("err = %v", err)
		}
		key := ports.WithActor(context.Background(), ports.Actor{ServiceCredentialID: "key-1"})
		if _, err := start(deepReadService(t, store), key); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("err = %v", err)
		}
		if len(store.requested) != 0 {
			t.Fatal("queued a refused deep read")
		}
	})
}
