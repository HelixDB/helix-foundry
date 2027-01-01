package foundryaskworker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// sends is an agent that sends events, then result.
func sends(events []string, result string) func(string, agentv1.Agent_AskServer) error {
	return func(_ string, stream agentv1.Agent_AskServer) error {
		for _, e := range events {
			if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: e}}); err != nil {
				return err
			}
		}
		return stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_ResultJson{ResultJson: result}})
	}
}

// Every attempt that asks has one row of the ledger, which hears what it has
// spent as the agent says it and ends at what its result says.
func TestAnswerRecordsItsSpend(t *testing.T) {
	h := newHarness(t)
	h.agent.ask = sends(slices.Concat(askEvents, spentEvents), answeredResult)
	if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered || settled[0].Spend.USDMicros != 31_000 {
		t.Fatalf("settled %+v", settled)
	}
	if len(h.store.events) != len(askEvents) {
		t.Fatalf("stored %d events: what it spent is no step of a question's", len(h.store.events))
	}
	runs := h.ledger.Runs()
	if len(runs) != 1 || !runs[0].Closed || !slices.Equal(runs[0].Reports, []int64{5_000, 12_000, 31_000}) {
		t.Fatalf("ledger %+v", runs)
	}
	if r := runs[0]; r.WorkspaceID != "ws-1" || r.SubjectID != "q-2" || r.Work != model.AIWorkQuestion || r.Payer != model.AIPayerHelix ||
		r.AskMicros != 500_000 || r.Partial {
		t.Fatalf("opened %+v", r.AISpend)
	}

	t.Run("a Foundry agent's question is another kind of work", func(t *testing.T) {
		h := newHarness(t)
		q := question(1)
		q.Origin = model.FoundryQuestionOriginAutomation
		h.run(t, q)
		if runs := h.ledger.Runs(); len(runs) != 1 || runs[0].Work != model.AIWorkAgentQuestion {
			t.Fatalf("ledger %+v", runs)
		}
	})

	t.Run("a free model of the workspace's own is recorded at nothing", func(t *testing.T) {
		h := newHarness(t)
		withFreeModel(t, h)
		h.ledger.Refuse(foundrystore.ErrAIUsedUp)
		h.agent.ask = sends(askEvents, strings.Replace(answeredResult, `"usd":0.031`, `"usd":0`, 1))
		if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionAnswered {
			t.Fatalf("settled %+v", settled)
		}
		if runs := h.ledger.Runs(); len(runs) != 1 || runs[0].Payer != model.AIPayerWorkspace || runs[0].Spent() != 0 || !runs[0].Closed {
			t.Fatalf("ledger %+v", runs)
		}
	})

	// Asked again after the load moved, in one attempt: one row, and the
	// second call's figures, which start over, add to what the first spent.
	t.Run("a question asked twice", func(t *testing.T) {
		h := newHarness(t)
		h.store.load.MarkerVersion = 2
		h.store.reconciles = map[string]bool{"foundry-v3": true}
		first := true
		h.agent.ask = func(req string, stream agentv1.Agent_AskServer) error {
			result := answeredResult
			if first {
				first, result = false, failedResult(engine.AskLoadMismatch)
			}
			return sends(spentEvents[:1], result)(req, stream)
		}
		if settled := h.run(t, question(1)); len(settled) != 1 || settled[0].Spend.USDMicros != 35_000 {
			t.Fatalf("settled %+v", settled)
		}
		// The engine's totals only grow; a result below its last event, as the
		// first's here, takes nothing back in the ledger.
		if runs := h.ledger.Runs(); len(runs) != 1 || !slices.Equal(runs[0].Reports, []int64{5_000, 9_000, 35_000}) {
			t.Fatalf("ledger %+v", runs)
		}
	})
}

// An attempt that loses its question, to a cancel or another worker, settles
// nothing, but its row still says what it spent and holds nothing more.
func TestALostAttemptKeepsItsSpend(t *testing.T) {
	h := newHarness(t)
	h.store.cancelAfter = 1
	h.agent.ask = func(_ string, stream agentv1.Agent_AskServer) error {
		for _, e := range slices.Concat(spentEvents, askEvents[:2]) {
			if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: e}}); err != nil {
				return err
			}
		}
		for i := 0; ; i++ {
			if err := stream.Send(&agentv1.AskEvent{Kind: &agentv1.AskEvent_EventJson{EventJson: askEvents[2]}}); err != nil {
				return err
			}
			if stream.Context().Err() != nil {
				return stream.Context().Err()
			}
		}
	}
	if settled := h.run(t, question(1)); len(settled) != 0 {
		t.Fatalf("a cancelled question was settled: %+v", settled)
	}
	if runs := h.ledger.Runs(); len(runs) != 1 || runs[0].Spent() != 12_000 || !runs[0].Closed {
		t.Fatalf("ledger %+v", runs)
	}
}

// An attempt the workspace's allowance refuses asks nothing.
func TestAnswerWithinTheAllowance(t *testing.T) {
	refused := func(t *testing.T, h *harness, q *model.FoundryQuestion) model.FoundryQuestionOutcome {
		t.Helper()
		h.task.process(context.Background(), q)
		if len(h.store.settled) != 1 || len(h.agent.calls()) != 0 || len(h.ledger.Runs()) != 0 {
			t.Fatalf("settled %+v after %d calls, ledger %+v", h.store.settled, len(h.agent.calls()), h.ledger.Runs())
		}
		return h.store.settled[0]
	}

	h := newHarness(t)
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	o := refused(t, h, question(1))
	if o.Status != model.FoundryQuestionFailed || !strings.HasPrefix(o.Error, "This workspace has used its AI for this period") ||
		!strings.Contains(o.Error, "An owner can") || o.Spend != (model.FoundryGraphJobSpend{}) {
		t.Fatalf("used up: %+v", o)
	}

	h, q := granteeHarness(t)
	h.ledger.Refuse(foundrystore.ErrAIUsedUp)
	if o := refused(t, h, q); o.Status != model.FoundryQuestionFailed || !strings.HasPrefix(o.Error, "Questions are paused here") {
		t.Fatalf("a grantee's: %+v", o)
	}

	h = newHarness(t)
	h.ledger.Refuse(foundrystore.ErrAIHeld)
	if o := refused(t, h, question(2)); o.RetryAt == nil || !o.Uncounted || o.Error != allowance.HeldWords {
		t.Fatalf("held: %+v", o)
	}

	h = newHarness(t)
	h.ledger.Fail(errors.New("connection reset"))
	if o := refused(t, h, question(1)); o.RetryAt == nil || o.Uncounted {
		t.Fatalf("a ledger that can't be reached: %+v", o)
	}
}

// A question failed past its attempts opens nothing: the claim closed what
// its last left open.
func TestAQuestionPastItsAttemptsOpensNothing(t *testing.T) {
	h := newHarness(t)
	h.agent.ask = func(string, agentv1.Agent_AskServer) error { return status.Error(codes.Internal, "asked") }
	if settled := h.run(t, question(3)); len(settled) != 1 || settled[0].Status != model.FoundryQuestionFailed || len(h.ledger.Runs()) != 0 {
		t.Fatalf("settled %+v, ledger %+v", settled, h.ledger.Runs())
	}
}
