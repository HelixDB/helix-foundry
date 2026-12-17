package ontologyplan

import (
	"testing"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

func TestMeasureRates(t *testing.T) {
	defaults := func(samples int) model.PlanRates {
		return model.PlanRates{USDMicrosPerUnit: DefaultUSDMicrosPerUnit, SecsPerUnit: DefaultSecsPerUnit, Samples: samples}
	}
	sample := func(usd, secs int64, units int) RateSample {
		return RateSample{USDMicros: usd, Secs: secs, Units: units}
	}
	many := make([]RateSample, 0, 25)
	for range 20 {
		many = append(many, sample(100, 10, 1))
	}
	for range 5 { // older than the newest 20: never read
		many = append(many, sample(1_000_000, 1000, 1))
	}
	for _, tc := range []struct {
		name    string
		samples []RateSample
		want    model.PlanRates
	}{
		{"none", nil, defaults(0)},
		{"two", []RateSample{sample(1, 1, 1), sample(2, 2, 1)}, defaults(2)},
		{"unusable ones left out", []RateSample{sample(1, 1, 0), sample(-1, 1, 1), sample(1, -1, 1), sample(5, 5, 1), sample(7, 7, 1)}, defaults(2)},
		{"odd: the middle", []RateSample{sample(900_000, 300, 3), sample(400_000, 100, 2), sample(1_000_000, 400, 4)},
			model.PlanRates{USDMicrosPerUnit: 250_000, SecsPerUnit: 100, Samples: 3}},
		{"even: the mean of the middles", []RateSample{sample(100, 10, 1), sample(200, 20, 1), sample(301, 31, 1), sample(1000, 100, 1)},
			model.PlanRates{USDMicrosPerUnit: 251, SecsPerUnit: 26, Samples: 4}},
		{"a free model", []RateSample{sample(0, 30, 1), sample(0, 60, 2), sample(0, 90, 3)},
			model.PlanRates{USDMicrosPerUnit: 0, SecsPerUnit: 30, Samples: 3}},
		{"the newest 20 only", many, model.PlanRates{USDMicrosPerUnit: 100, SecsPerUnit: 10, Samples: 20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MeasureRates(tc.samples); got != tc.want {
				t.Fatalf("MeasureRates = %+v, want %+v", got, tc.want)
			}
		})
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
	got := Estimate(plan, model.PlanRates{USDMicrosPerUnit: 333_333, SecsPerUnit: 40, Samples: 3})
	if !got.Measured || got.USDMicros != 1_333_332 || got.Secs != 160 || got.CeilingUSDMicros != 1_999_998 || len(got.Entries) != 2 ||
		got.Entries[1] != (model.PlanEntryEstimate{Units: 3, USDMicros: 999_999, Secs: 120}) || got.Rates.Samples != 3 {
		t.Fatalf("Estimate = %+v", got)
	}
	// The ceiling rounds up.
	odd := Estimate(model.DraftPlan{Entries: []model.PlanEntry{draft("core", nil, tbl("a"))}}, model.PlanRates{USDMicrosPerUnit: 3, SecsPerUnit: 1})
	if odd.CeilingUSDMicros != 5 || odd.Measured {
		t.Fatalf("Estimate = %+v, want a ceiling of 5, not measured", odd)
	}
	free := Estimate(plan, model.PlanRates{SecsPerUnit: 40, Samples: 5})
	if free.USDMicros != 0 || free.CeilingUSDMicros != 0 || free.Secs != 160 {
		t.Fatalf("a free model's Estimate = %+v", free)
	}
}
