package ontologyplan

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// DefaultUSDMicrosPerUnit and DefaultSecsPerUnit are a unit's rates
	// while the workspace has drafted too little to measure its own: from
	// the agent's "$3-6, 10-20 minutes" a draft, until production events
	// replace them.
	DefaultUSDMicrosPerUnit int64 = 250_000
	DefaultSecsPerUnit      int64 = 45
	// MinRateSamples is the drafts of a kind (plan steps, whole drafts)
	// measured below which that kind doesn't measure the rates.
	MinRateSamples = 3
	// MaxRateSamples is the most drafts of a kind measured: the newest.
	MaxRateSamples = 20
	// minUnitCap and maxUnitCap bound UnitCap.
	minUnitCap = 5
	maxUnitCap = 30
	// unitCapShare is the share of a turn's caps UnitCap plans to use,
	// leaving room for a slow step.
	unitCapShare = 0.8
	// ceilingShare is the default ceiling over an estimate.
	ceilingShare = 1.5
)

// ScopedSpendRatio is how much more a plan step spends a source than a
// whole draft does: a scoped turn reads the frozen base beside its own
// sources, so it spends more on each. Measured once, on the subgraph
// drafting acceptance stack: four plan steps spent $0.895 where whole
// drafts' rates estimated $0.47, 1.9 times. It scales whole drafts' spend only
// until the workspace's own plan steps measure their rates (BasisSteps).
// Time is not scaled: that run measured none.
const ScopedSpendRatio = 1.9

// Basis is what a plan's rates were measured from.
type Basis int

const (
	// BasisDefault is the defaults: fewer than MinRateSamples of either
	// kind of draft to measure.
	BasisDefault Basis = iota
	// BasisDrafts is the workspace's whole drafts, their spend scaled by
	// ScopedSpendRatio: fewer than MinRateSamples plan steps to measure.
	BasisDrafts
	// BasisSteps is the workspace's own plan steps.
	BasisSteps
)

// Rates are a plan step's rates a unit and what they were measured from.
// The stored estimate keeps no Basis: it reads back from Measured
// (BasisSteps) and Samples (BasisDrafts has at least MinRateSamples,
// BasisDefault fewer), which is how the site words it.
type Rates struct {
	model.PlanRates
	Basis Basis
}

// RateSample is one succeeded draft of the workspace, whole or a plan
// step: what it spent and took, and its units (a whole draft's input's
// tables, files and sets; a step's own sources). The caller reads a draft
// from before spend was kept (spent_usd_micros 0) by its progress's USD.
type RateSample struct {
	USDMicros int64
	Secs      int64
	Units     int
}

// SampleOf is a stored draft (store.ListOntologyRateSamples,
// ListOntologyStepRateSamples) as StepRates reads it: a draft from before
// spend was kept (no SpentUSDMicros) by its progress's USD.
//
//	SampleOf(model.OntologyRateSample{ProgressUSD: 1.5, Secs: 300, Units: 3}) // {USDMicros: 1500000, Secs: 300, Units: 3}
func SampleOf(r model.OntologyRateSample) RateSample {
	usd := r.SpentUSDMicros
	if usd == 0 {
		usd = int64(math.Round(r.ProgressUSD * 1e6))
	}
	return RateSample{USDMicros: usd, Secs: r.Secs, Units: r.Units}
}

// RateStore reads the workspace's drafts that measure a plan's rates.
type RateStore interface {
	// ListOntologyRateSamples lists the newest succeeded whole drafts.
	ListOntologyRateSamples(ctx context.Context, workspaceID string, limit int) ([]model.OntologyRateSample, error)
	// ListOntologyStepRateSamples lists the newest succeeded plan steps.
	ListOntologyStepRateSamples(ctx context.Context, workspaceID string, limit int) ([]model.OntologyRateSample, error)
}

// ReadRates are a plan step's rates from the workspace's newest drafts
// (StepRates). A read that fails is an error a retry may clear.
func ReadRates(ctx context.Context, s RateStore, workspaceID string) (Rates, error) {
	steps, err := s.ListOntologyStepRateSamples(ctx, workspaceID, MaxRateSamples)
	if err != nil {
		return Rates{}, fmt.Errorf("read the workspace's plan steps: %w", err)
	}
	drafts, err := s.ListOntologyRateSamples(ctx, workspaceID, MaxRateSamples)
	if err != nil {
		return Rates{}, fmt.Errorf("read the workspace's drafts: %w", err)
	}
	sampled := func(stored []model.OntologyRateSample) []RateSample {
		out := make([]RateSample, 0, len(stored))
		for _, r := range stored {
			out = append(out, SampleOf(r))
		}
		return out
	}
	return StepRates(sampled(steps), sampled(drafts)), nil
}

// StepRates are a plan step's rates a unit, each list newest first: the
// medians of the plan steps' own spend and time a unit while at least
// MinRateSamples of them measure it (BasisSteps), else the whole drafts'
// with their spend times ScopedSpendRatio (BasisDrafts), else the defaults
// (BasisDefault). Only the first MaxRateSamples of each are read; a sample
// without units, or with a negative spend or time, is left out. Samples
// are the steps measured for BasisSteps, else the drafts.
//
//	StepRates(nil, []RateSample{{USDMicros: 900_000, Secs: 300, Units: 3}, {USDMicros: 400_000, Secs: 100, Units: 2}, {USDMicros: 1_000_000, Secs: 400, Units: 4}})
//	// {{USDMicrosPerUnit: 475000, SecsPerUnit: 100, Samples: 3}, BasisDrafts}
func StepRates(steps, drafts []RateSample) Rates {
	if rates, ok := measure(steps); ok {
		return Rates{PlanRates: rates, Basis: BasisSteps}
	}
	rates, ok := measure(drafts)
	if !ok {
		return Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: DefaultUSDMicrosPerUnit, SecsPerUnit: DefaultSecsPerUnit, Samples: rates.Samples}}
	}
	rates.USDMicrosPerUnit = int64(math.Round(float64(rates.USDMicrosPerUnit) * ScopedSpendRatio))
	return Rates{PlanRates: rates, Basis: BasisDrafts}
}

// measure is the medians of the newest MaxRateSamples samples' spend and
// time a unit, and whether at least MinRateSamples were usable; Samples is
// how many were either way.
func measure(samples []RateSample) (model.PlanRates, bool) {
	var usd, secs []float64
	for _, s := range samples[:min(len(samples), MaxRateSamples)] {
		if s.Units <= 0 || s.USDMicros < 0 || s.Secs < 0 {
			continue
		}
		usd = append(usd, float64(s.USDMicros)/float64(s.Units))
		secs = append(secs, float64(s.Secs)/float64(s.Units))
	}
	if len(usd) < MinRateSamples {
		return model.PlanRates{Samples: len(usd)}, false
	}
	return model.PlanRates{USDMicrosPerUnit: int64(math.Round(median(usd))), SecsPerUnit: int64(math.Round(median(secs))), Samples: len(usd)}, true
}

// median is the middle of xs, or the mean of the two middles; xs is not
// empty.
func median(xs []float64) float64 {
	slices.Sort(xs)
	mid := len(xs) / 2
	if len(xs)%2 == 1 {
		return xs[mid]
	}
	return (xs[mid-1] + xs[mid]) / 2
}

// Limits are one turn's caps (foundry.ontology.agent.limits): its spend in
// micro-USD and its time in seconds; 0 is no cap.
type Limits struct {
	MaxUSDMicros int64
	MaxWallSecs  int64
}

// UnitCap is the most own sources one entry drafts in a step: 80% of the
// units a turn's caps pay for at rates, the tighter of spend and time,
// between 5 and 30. A cap that is 0, or a rate that is (a model that costs
// nothing), bounds nothing; with neither bounding, it is 30.
//
//	UnitCap(Limits{MaxUSDMicros: 5_000_000, MaxWallSecs: 1200}, model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 45}) // 16
func UnitCap(limits Limits, rates model.PlanRates) int {
	units := math.Inf(1)
	if limits.MaxUSDMicros > 0 && rates.USDMicrosPerUnit > 0 {
		units = float64(limits.MaxUSDMicros) / float64(rates.USDMicrosPerUnit)
	}
	if limits.MaxWallSecs > 0 && rates.SecsPerUnit > 0 {
		units = min(units, float64(limits.MaxWallSecs)/float64(rates.SecsPerUnit))
	}
	if math.IsInf(units, 1) {
		return maxUnitCap
	}
	return min(max(int(math.Floor(unitCapShare*units)), minUnitCap), maxUnitCap)
}

// Estimate is what a plan is expected to cost and take at rates: each
// entry its own sources' units times the rates, their sum, and the default
// ceiling Confirm proposes, 1.5 times the spend, rounded up. Measured is
// rates from the workspace's own plan steps (BasisSteps). An entry's estimate is not
// cut to a turn's caps: Validate keeps its units under UnitCap, which
// leaves a fifth of them to spare.
//
//	Estimate(plan /* entries of 2 and 3 sources */, Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 45}})
//	// {Entries: [{2, 500000, 90}, {3, 750000, 135}], USDMicros: 1250000, Secs: 225, CeilingUSDMicros: 1875000}
func Estimate(plan model.DraftPlan, rates Rates) model.PlanEstimate {
	out := model.PlanEstimate{Rates: rates.PlanRates, Measured: rates.Basis == BasisSteps}
	for _, e := range plan.Entries {
		units := len(e.Sources)
		entry := model.PlanEntryEstimate{Units: units, USDMicros: int64(units) * rates.USDMicrosPerUnit, Secs: int64(units) * rates.SecsPerUnit}
		out.Entries = append(out.Entries, entry)
		out.USDMicros += entry.USDMicros
		out.Secs += entry.Secs
	}
	out.CeilingUSDMicros = int64(math.Ceil(ceilingShare * float64(out.USDMicros)))
	return out
}
