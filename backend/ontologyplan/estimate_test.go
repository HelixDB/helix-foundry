package ontologyplan

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestStepRates(t *testing.T) {
	defaults := func(samples int) Rates {
		return Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: DefaultUSDMicrosPerUnit, SecsPerUnit: DefaultSecsPerUnit, Samples: samples}}
	}
	sample := func(usd, secs int64, units int) RateSample {
		return RateSample{USDMicros: usd, Secs: secs, Units: units}
	}
	steps := func(usd, secs int64, n int) Rates {
		return Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: usd, SecsPerUnit: secs, Samples: n}, Basis: BasisSteps}
	}
	drafts := func(usd, secs int64, n int) Rates {
		return Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: usd, SecsPerUnit: secs, Samples: n}, Basis: BasisDrafts}
	}
	many := make([]RateSample, 0, 25)
	for range 20 {
		many = append(many, sample(100, 10, 1))
	}
	for range 5 { // older than the newest 20: never read
		many = append(many, sample(1_000_000, 1000, 1))
	}
	three := []RateSample{sample(900_000, 300, 3), sample(400_000, 100, 2), sample(1_000_000, 400, 4)}
	for _, tc := range []struct {
		name          string
		steps, drafts []RateSample
		want          Rates
	}{
		{"none", nil, nil, defaults(0)},
		{"two drafts", nil, []RateSample{sample(1, 1, 1), sample(2, 2, 1)}, defaults(2)},
		{"two steps and two drafts: neither measures", []RateSample{sample(1, 1, 1), sample(2, 2, 1)}, []RateSample{sample(1, 1, 1), sample(2, 2, 1)},
			defaults(2)},
		{"unusable ones left out", nil, []RateSample{sample(1, 1, 0), sample(-1, 1, 1), sample(1, -1, 1), sample(5, 5, 1), sample(7, 7, 1)}, defaults(2)},
		{"drafts, odd: the middle, spend scaled", nil, three, drafts(475_000, 100, 3)},
		{"drafts, even: the mean of the middles", nil, []RateSample{sample(100, 10, 1), sample(200, 20, 1), sample(301, 31, 1), sample(1000, 100, 1)},
			drafts(477, 26, 4)},
		{"drafts of a free model", nil, []RateSample{sample(0, 30, 1), sample(0, 60, 2), sample(0, 90, 3)}, drafts(0, 30, 3)},
		{"the newest 20 drafts only", nil, many, drafts(190, 10, 20)},
		{"steps measure, unscaled", three, many, steps(250_000, 100, 3)},
		{"the newest 20 steps only", many, three, steps(100, 10, 20)},
		{"steps with too few usable: drafts, scaled", []RateSample{sample(1, 1, 0), sample(5, 5, 1), sample(7, 7, 1)}, three, drafts(475_000, 100, 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StepRates(tc.steps, tc.drafts); got != tc.want {
				t.Fatalf("StepRates = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// rateStore answers ReadRates' two reads, or fails one.
type rateStore struct {
	steps, drafts       []model.OntologyRateSample
	stepsErr, draftsErr error
}

func (s rateStore) ListOntologyRateSamples(_ context.Context, _ string, limit int) ([]model.OntologyRateSample, error) {
	if limit != MaxRateSamples {
		return nil, fmt.Errorf("asked for %d drafts", limit)
	}
	return s.drafts, s.draftsErr
}

func (s rateStore) ListOntologyStepRateSamples(_ context.Context, _ string, limit int) ([]model.OntologyRateSample, error) {
	if limit != MaxRateSamples {
		return nil, fmt.Errorf("asked for %d steps", limit)
	}
	return s.steps, s.stepsErr
}

func TestReadRates(t *testing.T) {
	ctx := context.Background()
	stored := []model.OntologyRateSample{{SpentUSDMicros: 400_000, Secs: 60, Units: 1}, {ProgressUSD: 0.4, Secs: 60, Units: 1},
		{SpentUSDMicros: 800_000, Secs: 120, Units: 2}}
	got, err := ReadRates(ctx, rateStore{drafts: stored}, "ws")
	if err != nil || got != (Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: 760_000, SecsPerUnit: 60, Samples: 3}, Basis: BasisDrafts}) {
		t.Fatalf("drafts alone: %+v, %v", got, err)
	}
	got, err = ReadRates(ctx, rateStore{steps: stored, drafts: stored}, "ws")
	if err != nil || got != (Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: 400_000, SecsPerUnit: 60, Samples: 3}, Basis: BasisSteps}) {
		t.Fatalf("steps: %+v, %v", got, err)
	}
	if _, err := ReadRates(ctx, rateStore{stepsErr: errors.New("down")}, "ws"); err == nil || err.Error() != "read the workspace's plan steps: down" {
		t.Fatalf("a failed read of the steps: %v", err)
	}
	if _, err := ReadRates(ctx, rateStore{draftsErr: errors.New("down")}, "ws"); err == nil || err.Error() != "read the workspace's drafts: down" {
		t.Fatalf("a failed read of the drafts: %v", err)
	}
}

func TestUnitCap(t *testing.T) {
	rates := model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 45}
	for _, tc := range []struct {
		name   string
		limits Limits
		rates  model.PlanRates
		want   int
	}{
		{"prod's caps", Limits{MaxUSDMicros: 5_000_000, MaxWallSecs: 1200}, rates, 16},
		{"time the tighter", Limits{MaxUSDMicros: 50_000_000, MaxWallSecs: 450}, rates, 8},
		{"at least 5", Limits{MaxUSDMicros: 250_000, MaxWallSecs: 1200}, rates, 5},
		{"at most 30", Limits{MaxUSDMicros: 500_000_000, MaxWallSecs: 100_000}, rates, 30},
		{"no caps", Limits{}, rates, 30},
		{"a free model, bounded by time", Limits{MaxUSDMicros: 5_000_000, MaxWallSecs: 1200}, model.PlanRates{SecsPerUnit: 45}, 21},
		{"no rates", Limits{MaxUSDMicros: 5_000_000, MaxWallSecs: 1200}, model.PlanRates{}, 30},
		{"spend alone", Limits{MaxUSDMicros: 2_500_000}, rates, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UnitCap(tc.limits, tc.rates); got != tc.want {
				t.Fatalf("UnitCap = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestEstimate(t *testing.T) {
	plan := model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a")), draft("sales", nil, tables(3, "s")...)}}
	got := Estimate(plan, Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: 333_333, SecsPerUnit: 40, Samples: 3}, Basis: BasisSteps})
	if !got.Measured || got.USDMicros != 1_333_332 || got.Secs != 160 || got.CeilingUSDMicros != 1_999_998 || len(got.Entries) != 2 ||
		got.Entries[1] != (model.PlanEntryEstimate{Units: 3, USDMicros: 999_999, Secs: 120}) || got.Rates.Samples != 3 {
		t.Fatalf("Estimate = %+v", got)
	}
	// The ceiling rounds up.
	odd := Estimate(model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a"))}}, Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: 3, SecsPerUnit: 1}})
	if odd.CeilingUSDMicros != 5 || odd.Measured {
		t.Fatalf("Estimate = %+v, want a ceiling of 5, not measured", odd)
	}
	// Whole drafts' rates, scaled, aren't measured on plan steps.
	scaled := Estimate(plan, Rates{PlanRates: model.PlanRates{USDMicrosPerUnit: 475_000, SecsPerUnit: 40, Samples: 5}, Basis: BasisDrafts})
	if scaled.Measured || scaled.Rates.Samples != 5 || scaled.USDMicros != 1_900_000 {
		t.Fatalf("a scaled Estimate = %+v", scaled)
	}
	free := Estimate(plan, Rates{PlanRates: model.PlanRates{SecsPerUnit: 40, Samples: 5}, Basis: BasisSteps})
	if free.USDMicros != 0 || free.CeilingUSDMicros != 0 || free.Secs != 160 {
		t.Fatalf("a free model's Estimate = %+v", free)
	}
}
