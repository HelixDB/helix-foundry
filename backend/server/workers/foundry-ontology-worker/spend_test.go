package foundryontologyworker

import (
	"context"
	"errors"
	"testing"

	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance/allowancetest"
)

// A draft's attempt opens its spend as the generation's, for its workspace.
// Refused, it says why: past the allowance for good, behind running work in
// seconds and uncounted, and a ledger that can't be read as any failure.
func TestDraftSpend(t *testing.T) {
	ctx := context.Background()
	gen := &model.OntologyGeneration{ID: "g1", WorkspaceID: "ws-1", OntologyID: "ont-1", Attempts: 1}
	ledger := &allowancetest.Ledger{}
	pay := payer(ledger.Meter())

	spend, err := pay(ctx, gen, model.AIPayerHelix)
	if err != nil {
		t.Fatal(err)
	}
	spend.Record(ctx, 300_000)
	spend.Close(ctx, 700_000)
	runs := ledger.Runs()
	if len(runs) != 1 || runs[0].SubjectID != "g1" || runs[0].WorkspaceID != "ws-1" || runs[0].Work != model.AIWorkDraft ||
		runs[0].AskMicros != draftHoldMicros || runs[0].Spent() != 700_000 || !runs[0].Closed {
		t.Fatalf("runs = %+v", runs)
	}

	for name, c := range map[string]struct {
		refusal              error
		permanent, uncounted bool
	}{
		"used up": {refusal: store.ErrAIUsedUp, permanent: true},
		"held":    {refusal: store.ErrAIHeld, uncounted: true},
	} {
		t.Run(name, func(t *testing.T) {
			ledger.Refuse(c.refusal)
			_, err := pay(ctx, gen, model.AIPayerHelix)
			var failure *drafting.Failure
			if !errors.As(err, &failure) || failure.Permanent != c.permanent || failure.Uncounted != c.uncounted || failure.Message == "" {
				t.Fatalf("failure = %+v", failure)
			}
			if _, err := pay(ctx, gen, model.AIPayerWorkspace); err != nil {
				t.Fatalf("a workspace's own key was refused: %v", err)
			}
		})
	}
	ledger.Fail(errors.New("the store is away"))
	_, err = pay(ctx, gen, model.AIPayerHelix)
	var failure *drafting.Failure
	if !errors.As(err, &failure) || failure.Permanent || failure.Uncounted {
		t.Fatalf("failure = %+v", failure)
	}
}
