package findings_test

import (
	"fmt"

	"github.com/helixdb/helix-foundry/backend/findings"
)

func observe(values ...float64) findings.Observations {
	obs := make([]findings.Obs, len(values))
	for i, v := range values {
		obs[i] = findings.Obs{T: int32(i), V: v}
	}
	o, err := findings.NewObservations(obs)
	if err != nil {
		panic(err)
	}
	return o
}

// Twenty monthly counts with ties (checked against pymannkendall): S counts
// the rising pairs less the falling ones, the variance is corrected for ties.
func ExampleMannKendall() {
	o := observe(3, 5, 5, 6, 8, 7, 7, 9, 10, 10, 10, 12, 11, 13, 14, 14, 15, 13, 16, 17)
	r, err := findings.MannKendall(o, findings.SerialNone)
	if err != nil {
		panic(err)
	}
	fmt.Printf("S=%.0f var=%.2f z=%.3f p=%.1e slope=%.3f\n", r.S, r.VarS, r.Z, r.P, r.Line.Slope)
	// Output: S=171 var=942.33 z=5.538 p=3.1e-08 slope=0.667
}

// Four years of a rising, seasonal monthly count. Hirsch and Slack's covariance
// as published is so wide with four years that even a perfect rise (S = 72,
// the most it can be) does not open at 0.01; AnalyzeLong's detrended covariance does.
func ExampleSeasonalKendall() {
	o := observe(49, 55, 63, 67, 58, 59, 60, 53, 43, 51, 47, 51, 61, 66, 69, 76, 73, 68, 65, 57, 57, 59, 61, 65,
		73, 75, 76, 86, 86, 74, 71, 67, 65, 65, 66, 71, 81, 89, 86, 94, 91, 88, 83, 76, 77, 75, 78, 79)
	raw, err := findings.SeasonalKendall(o, 12, findings.CovRaw)
	if err != nil {
		panic(err)
	}
	det, err := findings.SeasonalKendall(o, 12, findings.CovDetrended)
	if err != nil {
		panic(err)
	}
	fmt.Printf("S=%.0f raw p=%.3f detrended p=%.1e slope=%.2f a month\n", raw.S, raw.P, det.P, raw.Line.Slope)
	// Output: S=72 raw p=0.044 detrended p=3.4e-12 slope=0.76 a month
}

// A level that steps from about 20 to about 36 after the 30th observation.
func ExamplePettitt() {
	o := observe(23, 16, 19, 18, 19, 21, 21, 22, 25, 14, 27, 19, 15, 19, 26, 22, 24, 18, 16, 18, 18, 20, 19, 23, 27, 24, 18, 23, 23, 25,
		35, 38, 40, 37, 35, 38, 38, 38, 35, 36, 34, 39, 37, 37, 36, 37, 34, 32, 33, 39, 28, 37, 35, 39, 37, 38, 38, 38, 37, 32)
	r, err := findings.Pettitt(o, findings.SerialNone)
	if err != nil {
		panic(err)
	}
	fmt.Printf("change before observation %d: K=%.0f p=%.1e, level %.0f to %.0f\n", r.After, r.K, r.P, r.Before, r.AfterMedian)
	// Output: change before observation 30: K=900 p=4.9e-10, level 20 to 37
}

// A history kept by tiers: daily for 90 days, whole weeks on their Monday
// before that. A watching hypothesis registered on 17 June splits its week in
// two: the days up to the 17th and the days after are never merged.
func ExampleHistory_Compact() {
	var h findings.History
	for d := findings.MustDay("2026-06-01"); d <= findings.MustDay("2026-10-27"); d++ {
		var err error
		if h, err = h.Add(d, 1); err != nil {
			panic(err)
		}
	}
	asOf := findings.MustDay("2026-10-27")
	registered := findings.MustDay("2026-06-17")
	c := h.Compact(asOf, []findings.Day{registered})
	fmt.Println(h.Len(), "points become", c.Len())
	for _, p := range c.Window(findings.MustDay("2026-06-01"), findings.MustDay("2026-06-28")) {
		fmt.Printf("%s n=%d\n", p.Day, p.N)
	}
	// Output:
	// 149 points become 102
	// 2026-06-01 n=7
	// 2026-06-08 n=7
	// 2026-06-15 n=3
	// 2026-06-18 n=4
	// 2026-06-22 n=7
}

// The packed form is one version byte and 16 bytes a point: LENGTH % 16 = 1.
func ExampleDecode() {
	h, _ := findings.History{}.Add(findings.MustDay("2026-10-27"), 0.125)
	b := h.Encode()
	back, err := findings.Decode(b)
	fmt.Println(len(b), len(b)%findings.PointBytes, err, back.Points())
	_, err = findings.Decode(b[:10])
	fmt.Println(err)
	// Output:
	// 17 1 <nil> [{2026-10-27 1 0.125}]
	// findings: points are not 1 + 16n bytes
}
