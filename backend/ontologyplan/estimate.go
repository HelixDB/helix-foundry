package ontologyplan

import (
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
	// MinRateSamples is the drafts measured below which the rates are the
	// defaults.
	MinRateSamples = 3
	// MaxRateSamples is the most drafts measured: the newest.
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

// RateSample is one succeeded unscoped draft of the workspace: what it
// spent and took, and its units (its input's tables, files and sets). The
// caller reads a draft from before spend was kept (spent_usd_micros 0) by
// its progress's USD.
type RateSample struct {
	USDMicros int64
	Secs      int64
	Units     int
}

// SampleOf is a stored draft (store.ListOntologyRateSamples) as
// MeasureRates reads it: a draft from before spend was kept (no
// SpentUSDMicros) by its progress's USD.
//
//	SampleOf(model.OntologyRateSample{ProgressUSD: 1.5, Secs: 300, Units: 3}) // {USDMicros: 1500000, Secs: 300, Units: 3}
func SampleOf(r model.OntologyRateSample) RateSample {
	usd := r.SpentUSDMicros
	if usd == 0 {
		usd = int64(math.Round(r.ProgressUSD * 1e6))
	}
	return RateSample{USDMicros: usd, Secs: r.Secs, Units: r.Units}
}

// MeasureRates is a unit's rates from the workspace's newest drafts, the
// first MaxRateSamples of samples: the medians of each one's spend and time
// a unit. A sample without units, or with a negative spend or time, is
// left out. Under MinRateSamples left, the rates are the defaults; Samples
// says how many were measured either way.
//
//	MeasureRates([]RateSample{{USDMicros: 900_000, Secs: 300, Units: 3}, {USDMicros: 400_000, Secs: 100, Units: 2}, {USDMicros: 1_000_000, Secs: 400, Units: 4}})
//	// {USDMicrosPerUnit: 250000, SecsPerUnit: 100, Samples: 3}
func MeasureRates(samples []RateSample) model.PlanRates {
	var usd, secs []float64
	for _, s := range samples[:min(len(samples), MaxRateSamples)] {
		if s.Units <= 0 || s.USDMicros < 0 || s.Secs < 0 {
			continue
		}
		usd = append(usd, float64(s.USDMicros)/float64(s.Units))
		secs = append(secs, float64(s.Secs)/float64(s.Units))
	}
	if len(usd) < MinRateSamples {
		return model.PlanRates{USDMicrosPerUnit: DefaultUSDMicrosPerUnit, SecsPerUnit: DefaultSecsPerUnit, Samples: len(usd)}
	}
	return model.PlanRates{USDMicrosPerUnit: int64(math.Round(median(usd))), SecsPerUnit: int64(math.Round(median(secs))), Samples: len(usd)}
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
// rates from at least MinRateSamples drafts. An entry's estimate is not
// cut to a turn's caps: Validate keeps its units under UnitCap, which
// leaves a fifth of them to spare.
//
//	Estimate(plan /* entries of 2 and 3 sources */, model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 45})
//	// {Entries: [{2, 500000, 90}, {3, 750000, 135}], USDMicros: 1250000, Secs: 225, CeilingUSDMicros: 1875000}
func Estimate(plan model.DraftPlan, rates model.PlanRates) model.PlanEstimate {
	out := model.PlanEstimate{Rates: rates, Measured: rates.Samples >= MinRateSamples}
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
