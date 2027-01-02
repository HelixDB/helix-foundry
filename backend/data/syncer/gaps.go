package syncer

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/connector"
)

// gapPeriods is how many of a table's unread periods a sync names.
const gapPeriods = 5

// setGaps notes what the last read of table got nothing about; none clears it.
func (r *run) setGaps(table string, gaps []connector.ReadGap) {
	if delete(r.gaps, table); len(gaps) > 0 {
		r.gaps[table] = gaps
	}
}

// gapTables is how many of the tables that share a line it names.
const gapTables = 3

// gapLines say in words for the owner which periods of each table its source
// gave nothing about: a line for each table and reason, with periods that
// meet as one. Tables that miss something of no period for one reason, as
// each does an account the source refuses, share its line.
func gapLines(gaps map[string][]connector.ReadGap) []string {
	shared := map[string][]string{} // by reason, the tables that name no period
	for _, table := range slices.Sorted(maps.Keys(gaps)) {
		for _, gap := range gaps[table] {
			if gap.Start.IsZero() && !slices.Contains(shared[gap.Reason], table) {
				shared[gap.Reason] = append(shared[gap.Reason], table)
			}
		}
	}
	var lines []string
	for _, table := range slices.Sorted(maps.Keys(gaps)) {
		periods := map[string][]connector.ReadGap{}
		for _, gap := range slices.SortedFunc(slices.Values(gaps[table]), func(a, b connector.ReadGap) int { return a.Start.Compare(b.Start) }) {
			of := periods[gap.Reason]
			if n := len(of); n > 0 && !gap.Start.After(of[n-1].End) {
				if gap.End.After(of[n-1].End) {
					of[n-1].End = gap.End
				}
				continue
			}
			periods[gap.Reason] = append(of, gap)
		}
		for _, reason := range slices.Sorted(maps.Keys(periods)) {
			var days []string
			for _, p := range periods[reason] {
				if p.Start.IsZero() {
					continue
				}
				day := p.Start.Format(time.DateOnly)
				if last := p.End.Add(-time.Nanosecond).Format(time.DateOnly); last != day {
					day += " to " + last
				}
				days = append(days, day)
			}
			line := table + ": " + reason
			if tables := shared[reason]; len(days) == 0 && len(tables) > 1 {
				if table != tables[0] {
					continue
				}
				named := strings.Join(tables[:min(len(tables), gapTables)], ", ")
				if more := len(tables) - gapTables; more > 0 {
					named += fmt.Sprintf(" and %d more", more)
				}
				line = named + ": " + reason
			}
			if more := len(days) - gapPeriods; more > 0 {
				// The newest, as those matter most.
				days = append([]string{fmt.Sprintf("%d earlier", more)}, days[more:]...)
			}
			if len(days) > 0 {
				line += " (" + strings.Join(days, ", ") + ")"
			}
			lines = append(lines, line)
		}
	}
	return lines
}
