// Package score holds the scorers of the findings evaluation (plan §14): a recording of a run is replayed or read
// back, scored against the generators' ground truth, and each gate prints one row of numbers against the plan's
// threshold. Nothing here tunes a threshold: the thresholds are the plan's.
package score

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Status is how a gate ended: Pass, Fail, or Pending when what it scores has not been recorded or run yet.
type Status string

const (
	Pass    Status = "PASS"
	Fail    Status = "FAIL"
	Pending Status = "PENDING"
)

// Row is one line of the gates table.
type Row struct {
	Gate      string
	Threshold string
	Measured  string
	Status    Status
	// Detail lists the failing or missing cases, one line each.
	Detail []string
}

// Verdict makes a row of a pass-or-fail check.
func Verdict(gate, threshold, measured string, ok bool, detail ...string) Row {
	s := Pass
	if !ok {
		s = Fail
	}
	return Row{Gate: gate, Threshold: threshold, Measured: measured, Status: s, Detail: detail}
}

// Waiting makes a row of a gate whose input does not exist yet.
func Waiting(gate, threshold, why string) Row {
	return Row{Gate: gate, Threshold: threshold, Measured: why, Status: Pending}
}

// Print writes the table and the detail of every row that did not pass, and reports whether every row passed
// (a pending row is not a pass).
func Print(w io.Writer, rows []Row) (allPass bool) {
	n := utf8.RuneCountInString
	gw, tw, mw := n("gate"), n("threshold (plan §14)"), n("measured")
	for _, r := range rows {
		gw, tw, mw = max(gw, n(r.Gate)), max(tw, n(r.Threshold)), max(mw, n(r.Measured))
	}
	line := func(a, b, c, d string) {
		fmt.Fprintf(w, "%-*s  %-*s  %-*s  %s\n", gw, a, tw, b, mw, c, d)
	}
	line("gate", "threshold (plan §14)", "measured", "result")
	line(strings.Repeat("-", gw), strings.Repeat("-", tw), strings.Repeat("-", mw), "------")
	allPass = true
	counts := map[Status]int{}
	for _, r := range rows {
		line(r.Gate, r.Threshold, r.Measured, string(r.Status))
		counts[r.Status]++
		allPass = allPass && r.Status == Pass
	}
	fmt.Fprintf(w, "\n%d pass, %d fail, %d pending\n", counts[Pass], counts[Fail], counts[Pending])
	for _, r := range rows {
		if r.Status == Pass || len(r.Detail) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s (%s):\n", r.Gate, r.Status)
		for _, d := range r.Detail {
			fmt.Fprintf(w, "  - %s\n", d)
		}
	}
	return allPass
}
