package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// memLedger is the ledger of AI work, in memory.
type memLedger struct {
	mu sync.Mutex
	// refused, when set, is every attempt's answer.
	refused error
	// usedUp is what a row says of the workspace's AI.
	usedUp bool
	rows   []*memSpend
}

// memSpend is an attempt's row: whose key it is on and what it reported.
type memSpend struct {
	ledger  *memLedger
	payer   model.AIPayer
	reports []int64
	closed  bool
}

func (l *memLedger) pay(_ context.Context, _ *model.OntologyGeneration, payer model.AIPayer) (Spend, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refused != nil {
		return nil, l.refused
	}
	row := &memSpend{ledger: l, payer: payer}
	l.rows = append(l.rows, row)
	return row, nil
}

func (s *memSpend) Record(_ context.Context, usdMicros int64) { s.report(usdMicros, false) }
func (s *memSpend) Close(_ context.Context, usdMicros int64)  { s.report(usdMicros, true) }
func (s *memSpend) UsedUp(context.Context) bool               { return s.ledger.usedUp }

func (s *memSpend) report(usdMicros int64, closed bool) {
	s.ledger.mu.Lock()
	defer s.ledger.mu.Unlock()
	s.reports, s.closed = append(s.reports, usdMicros), closed
}

// only is the ledger's one row, closed.
func (l *memLedger) only(t *testing.T) *memSpend {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.rows) != 1 || !l.rows[0].closed {
		t.Fatalf("ledger = %+v, want one closed row", l.rows)
	}
	return l.rows[0]
}

const half = `{"event":"usage","usage":{"input":10,"cache_read":0,"cache_write":0,"output":5,"usd":0.5}}`

// A turn records what it spends as it goes, and its end is the result's.
func TestGeneratorRecordsSpend(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, func(stream agentv1.Agent_TurnServer) error {
		if err := send(stream, []string{half}, ""); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
		return send(stream, nil, testResult(`"done"`, 4))
	})
	h.generator.ReportEvery = 10 * time.Millisecond
	result, err := h.generator.Run(ctx, generation(), h.report)
	if err != nil {
		t.Fatal(err)
	}
	row := h.ledger.only(t)
	if row.payer != model.AIPayerHelix || !slices.Contains(row.reports, 500_000) || row.reports[len(row.reports)-1] != result.SpentUSDMicros ||
		result.SpentUSDMicros != 1_250_000 {
		t.Fatalf("row = %+v, result spent %d", row, result.SpentUSDMicros)
	}
}

// A turn that carries on from others records its own spend: theirs is in the
// ledger already, though its progress shows them all.
func TestGeneratorRecordsItsOwnTurn(t *testing.T) {
	h := newHarness(t, func(stream agentv1.Agent_TurnServer) error {
		if err := send(stream, []string{half}, ""); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
		return errors.New("the agent went away")
	})
	h.generator.ReportEvery = 10 * time.Millisecond
	gen := generation()
	gen.TurnState = []byte(`{"draft":{"rev":3}}`)
	gen.Progress = &model.OntologyGenerationProgress{Continues: 1, Resume: &model.OntologyGenerationResume{DraftRev: 3, Steps: 20, USD: 4, WallSecs: 60}}
	result, err := h.generator.Run(context.Background(), gen, h.report)
	if err == nil || result.Progress.USD != 4.5 {
		t.Fatalf("progress = %+v, %v", result.Progress, err)
	}
	if row := h.ledger.only(t); slices.Max(row.reports) != 500_000 {
		t.Fatalf("reports = %v, want this turn's alone", row.reports)
	}
}

// An attempt that loses its lease closes its row at what it had spent.
func TestGeneratorCancelledRecordsSpend(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := newHarness(t, func(stream agentv1.Agent_TurnServer) error {
		if err := send(stream, []string{half}, ""); err != nil {
			return err
		}
		<-stream.Context().Done()
		return stream.Context().Err()
	})
	h.generator.ReportEvery = 10 * time.Millisecond
	_, err := h.generator.Run(ctx, generation(), func(_ context.Context, p model.OntologyGenerationProgress) {
		if p.USD > 0 {
			cancel()
		}
	})
	if err == nil {
		t.Fatal("a cancelled turn succeeded")
	}
	if row := h.ledger.only(t); row.reports[len(row.reports)-1] != 500_000 {
		t.Fatalf("reports = %v", row.reports)
	}
}

// A proposal is one call: its row closes at what the call cost, and a call
// that never answered cost nothing anyone knows of.
func TestProposeRecordsSpend(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(string) (string, error)
		want   int64
	}{
		"planned": {func(string) (string, error) { return planDone(), nil }, 40_000},
		"failed":  {func(string) (string, error) { return "", errors.New("the agent went away") }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h, gen := planHarness(t, c.answer)
			_, _ = h.generator.Propose(context.Background(), gen, 16, h.report)
			if row := h.ledger.only(t); row.payer != model.AIPayerHelix || !slices.Equal(row.reports, []int64{c.want}) {
				t.Fatalf("row = %+v", row)
			}
		})
	}
}

// An attempt the ledger refuses calls no model, and neither does a proposal.
func TestGeneratorRefusedCallsNoModel(t *testing.T) {
	refused := &drafting.Failure{Message: "the AI is used up", Permanent: true}
	h := newHarness(t, respond(`"done"`))
	h.ledger.refused = refused
	if result, err := h.generator.Run(context.Background(), generation(), h.report); asFailure(t, err) != refused || result.Began {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if calls := h.agent.calls(); len(calls) != 0 {
		t.Fatalf("the agent was called %d times", len(calls))
	}
	h, gen := planHarness(t, func(string) (string, error) { t.Error("a refused proposal called the agent"); return planDone(), nil })
	h.ledger.refused = refused
	if _, err := h.generator.Propose(context.Background(), gen, 16, h.report); asFailure(t, err) != refused {
		t.Fatal(err)
	}
}
