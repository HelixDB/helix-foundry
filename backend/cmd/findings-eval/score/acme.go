package score

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A plant is a finding (or the absence of one) the Acme generator buried in the eval snapshots: plan §14's table.
// Each is found by the family and key of the signal the detectors make, then its numbers are held to the
// generator's SQL. The snapshot is the recording the plant lives in: the anchor, or the week after it.

// Expect is what a plant should come to.
type Expect string

const (
	ExpectFound      Expect = "found"
	ExpectSuppressed Expect = "suppressed"
	ExpectRetargeted Expect = "retargeted"
)

// Plant is one row of the §14 table that a replay of measures can score.
type Plant struct {
	ID       string
	Expect   Expect
	Snapshot string
	// Recall says it counts towards the recall of P1–P5 and P9–P13 (100% required).
	Recall bool
	// Match picks the signals that are the plant.
	Match func(o Observed) bool
	// Numbers are strings the plant's text must carry: the generator's numbers, as the detector words them.
	Numbers []string
}

func isKey(o Observed, fam model.FindingFamily, kind model.FindingKind, parts ...string) bool {
	if o.Signal.Family != fam || o.Signal.Kind != kind {
		return false
	}
	for _, p := range parts {
		if !strings.Contains(o.Key, p) {
			return false
		}
	}
	return true
}

// Plants are P1–P7 and P9–P14; P8, P15 and P16 are scored from published findings (ScorePublished).
var Plants = []Plant{
	{ID: "P1", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{"ACC-1003", "38%"},
		Match: func(o Observed) bool {
			return isKey(o, model.FamilyConcentration, model.FindingInsight, "share|Invoice|amount_usd") && !strings.HasSuffix(o.Key, "|top5")
		}},
	{ID: "P2", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{"240"},
		Match: func(o Observed) bool {
			return isKey(o, model.FamilySegmentTrend, model.FindingChange, "segmented|status|overdue|window|Invoice")
		}},
	{ID: "P3", Expect: ExpectFound, Snapshot: "anchor+7d", Recall: true, Numbers: []string{"Enterprise"},
		Match: func(o Observed) bool { return isKey(o, model.FamilyMix, model.FindingChange, "values|Account|segment") }},
	{ID: "P4", Expect: ExpectFound, Snapshot: "anchor+7d", Recall: true,
		Match: func(o Observed) bool {
			return isKey(o, model.FamilyBreaks, model.FindingChange, "ticket_closed_after_opened")
		}},
	{ID: "P5", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{"2026-08"},
		Match: func(o Observed) bool { return isKey(o, model.FamilyFreshness, model.FindingInsight, "MonthlyUsage") }},
	{ID: "P6", Expect: ExpectSuppressed, Snapshot: "anchor+7d",
		Match: func(o Observed) bool {
			return o.Signal.Family == model.FamilyVolume && strings.Contains(o.Key, "|Contact")
		}},
	{ID: "P7", Expect: ExpectRetargeted, Snapshot: "anchor",
		Match: func(o Observed) bool {
			return isKey(o, model.FamilySegmentTrend, model.FindingChange, "segmented|segment|SMB|window|Subscription|ended_on")
		}},
	{ID: "P9", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{"Growth"},
		Match: func(o Observed) bool {
			return isKey(o, model.FamilyOutlier, model.FindingInsight, "spread|Subscription|discount_pct|plan")
		}},
	{ID: "P10", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{"14.7", "10.5"},
		Match: func(o Observed) bool {
			return isKey(o, model.FamilyCycleTime, model.FindingChange, "span|Invoice|issued_on|paid_on")
		}},
	{ID: "P11", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{"30"},
		Match: func(o Observed) bool { return isKey(o, model.FamilySourceGap, model.FindingInsight, "stated|Account|") }},
	{ID: "P12", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{"400"},
		Match: func(o Observed) bool {
			return isKey(o, model.FamilyCoverage, model.FindingInsight, "lacks|Invoice|invoice_for")
		}},
	{ID: "P13", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{"ACC-1027"},
		Match: func(o Observed) bool {
			return isKey(o, model.FamilyHub, model.FindingInsight, "degree|Contact|contact_at")
		}},
	{ID: "P14", Expect: ExpectFound, Snapshot: "anchor",
		Match: func(o Observed) bool {
			return o.Signal.Family == model.FamilyLongTrend && o.Signal.Kind == model.FindingInsight && strings.Contains(o.Key, "Ticket") &&
				strings.Contains(o.Key, "opened") && strings.Contains(o.Text, "risen")
		}},
}

// PlantResult is one plant scored.
type PlantResult struct {
	ID      string
	Expect  Expect
	OK      bool
	Why     string
	Matched int
}

// ScorePlants scores the plants of one snapshot's replay and counts the findings no plant explains. A plant of
// another snapshot is skipped.
func ScorePlants(snapshot string, rep Replay) (results []PlantResult, unexplained []string) {
	explained := map[int]bool{}
	for _, p := range Plants {
		if p.Snapshot != snapshot {
			continue
		}
		r := PlantResult{ID: p.ID, Expect: p.Expect}
		var hits []Observed
		for i, o := range rep.Observed {
			if p.Match(o) {
				hits = append(hits, o)
				explained[i] = true
			}
		}
		verified := slices.DeleteFunc(slices.Clone(hits), func(o Observed) bool { return !o.Verified })
		r.Matched = len(verified)
		switch p.Expect {
		case ExpectFound:
			switch {
			case len(hits) == 0:
				r.Why = "no signal of the family and key"
			case len(verified) == 0:
				r.Why = "the gate rejected it: " + rejection(hits[0])
			default:
				r.OK = true
				for _, n := range p.Numbers {
					if !slices.ContainsFunc(verified, func(o Observed) bool { return strings.Contains(o.Text, n) }) {
						r.OK, r.Why = false, fmt.Sprintf("its text %q lacks %q", verified[0].Text, n)
						break
					}
				}
			}
		case ExpectSuppressed:
			// a suppression is only shown when the Contact count had a baseline that the guard held it against
			guarded := slices.ContainsFunc(rep.Rec.Measures, func(m RecMeasure) bool {
				return m.Family == model.FamilyVolume && slices.Contains(m.Types, "Contact") && m.Base != nil
			})
			r.OK = len(hits) == 0 && guarded
			switch {
			case len(hits) > 0:
				r.Why = fmt.Sprintf("%d finding(s) made: %q", len(hits), hits[0].Text)
			case !guarded:
				r.Why = "the recording has no baseline of the Contact count, so nothing was suppressed"
			}
		case ExpectRetargeted:
			// the segment's own finding publishes and the total's window trend does not
			total := slices.ContainsFunc(rep.Observed, func(o Observed) bool {
				return o.Signal.Family == model.FamilyTrend && strings.Contains(o.Key, "Subscription|ended_on")
			})
			r.OK = len(verified) > 0 && !total
			switch {
			case len(verified) == 0:
				r.Why = "no finding on the segment"
			case total:
				r.Why = "the total's own trend was published as well"
			}
		}
		results = append(results, r)
	}
	for i, o := range rep.Observed {
		if !explained[i] && o.Verified {
			unexplained = append(unexplained, fmt.Sprintf("%s %s: %s", o.Signal.Family, o.Key, o.Text))
		}
	}
	return results, unexplained
}

func rejection(o Observed) string { return fmt.Sprintf("%+v", o.Verdict) }

// Churn is the share of the fingerprints of the first reload that the others do not all keep, and the ones they
// add: fingerprint churn across re-loads of the same data (plan §14: at most 5%).
func Churn(reloads [][]string) float64 {
	if len(reloads) < 2 || len(reloads[0]) == 0 {
		return math.NaN()
	}
	first := map[string]bool{}
	for _, f := range reloads[0] {
		first[f] = true
	}
	changed := 0
	for fp := range first {
		for _, other := range reloads[1:] {
			if !slices.Contains(other, fp) {
				changed++
				break
			}
		}
	}
	for _, other := range reloads[1:] {
		for _, fp := range other {
			if !first[fp] {
				changed++
				break
			}
		}
	}
	return float64(changed) / float64(len(first))
}

// ScorePublished scores P8 (a decision on renewal_due with at least one Verified flip), P15 and P16 (emerging
// findings) from the findings a stack run published.
func ScorePublished(pub []Published) []PlantResult {
	find := func(f func(Published) bool) (Published, bool) {
		i := slices.IndexFunc(pub, f)
		if i < 0 {
			return Published{}, false
		}
		return pub[i], true
	}
	var out []PlantResult
	p8 := PlantResult{ID: "P8", Expect: ExpectFound, Why: "no decision on renewal_due"}
	if d, ok := find(func(p Published) bool {
		return p.Kind == "decision" && (strings.Contains(p.Text, "renewal_due") || p.Family == "flags")
	}); ok {
		p8.Matched = d.FlipsVerified
		p8.OK = d.FlipsVerified >= 1
		p8.Why = ""
		if !p8.OK {
			p8.Why = "the decision has no verified flip"
		}
	}
	out = append(out, p8)
	for _, p := range []struct{ id, series string }{{"P15", "ticket_closed_after_opened"}, {"P16", "started_on"}} {
		r := PlantResult{ID: p.id, Expect: ExpectFound, Why: "no emerging finding on " + p.series}
		if _, ok := find(func(q Published) bool { return q.Kind == "emerging" && strings.Contains(q.Series+q.Text, p.series) }); ok {
			r.OK, r.Why, r.Matched = true, "", 1
		}
		out = append(out, r)
	}
	return out
}
