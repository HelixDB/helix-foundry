package api

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/shopspring/decimal"

	"github.com/helixdb/helix-foundry/backend/findings"
)

// rankValues are the numbers the dry run's rows hold in the rank column, for the criterion the hunt ranks by.
func rankValues(c findings.Criteria, criterion string, rows [][]json.RawMessage) []float64 {
	if c.Rank == nil || c.Rank.Criterion != criterion {
		return nil
	}
	var out []float64
	for _, row := range rows {
		var v float64
		if int(c.Rank.Col) < len(row) && json.Unmarshal(row[c.Rank.Col], &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

// withRankScale fixes the rank's scale at the median of what the dry run read (plan §3: "fixed at confirm: dry-run
// median"). With no positive number to take it from the scale stays as written, which the draft says.
func withRankScale(c findings.Criteria, counts []huntCount) (findings.Criteria, []string) {
	if c.Rank == nil {
		return c, nil
	}
	var values []float64
	for _, hc := range counts {
		if hc.name == c.Rank.Criterion {
			values = append(values, hc.ranks...)
		}
	}
	slices.Sort(values)
	rank := *c.Rank
	if len(values) == 0 || values[len(values)/2] <= 0 {
		c.Rank = &rank
		return c, []string{fmt.Sprintf("the order by %q has no number to set its scale from yet: the scale is %s", rank.Criterion, rank.Scale)}
	}
	rank.Scale = decimal.NewFromFloat(values[len(values)/2])
	c.Rank = &rank
	return c, nil
}
