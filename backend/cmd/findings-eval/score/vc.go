package score

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Lead is a published lead as the eval reads it back: its subject's identity and what it cites.
type Lead struct {
	Domain         string  `json:"domain"`
	Alt            string  `json:"alt,omitempty"`
	AnchorOn       string  `json:"anchor_on,omitempty"`
	SuccessOn      string  `json:"success_on,omitempty"`
	SuccessAmount  float64 `json:"success_amount,omitempty"`
	SuccessSource  string  `json:"success_source,omitempty"`
	CitesQuote     bool    `json:"cites_quote,omitempty"`
	Status         string  `json:"status,omitempty"`
	NotRechecked   bool    `json:"not_rechecked,omitempty"`
	ReOpened       bool    `json:"reopened,omitempty"`
	ConfidenceNote string  `json:"confidence_note,omitempty"`
}

// RunLeads are the leads one run published (new ones), for coverage across runs and re-raise checks.
type RunLeads struct {
	Leads []string `json:"leads"`
}

// HuntCoverage is the run's own numbers: what the hunt measured of its subjects.
type HuntCoverage struct {
	SuccessCoverage float64 `json:"success_coverage"`
	Reached         uint32  `json:"reached,omitempty"`
	Of              uint32  `json:"of,omitempty"`
	// MissTests is how many groups the pass's miss pattern tested, the m its level is held to.
	MissTests uint32 `json:"miss_tests,omitempty"`
}

// HuntPhase is the hunt as one phase of a recording left it: the criteria it ran under, read for what the planted
// variants change, and the success coverage its last pass published.
type HuntPhase struct {
	Phase string `json:"phase"`
	// Rev is the criteria's revision: a hunt starts at 1 and each confirmed variant makes the next.
	Rev uint32 `json:"rev"`
	// Sector are the thesis sector's conditions, "<op> <value>", sorted; Path says an alternative's anchor walks `founded`.
	Sector   []string      `json:"sector,omitempty"`
	Path     bool          `json:"path,omitempty"`
	Coverage *HuntCoverage `json:"coverage,omitempty"`
	// NoHunt says the phase's dump held no hunt goal row: nothing of it can be compared, and it fails.
	NoHunt bool `json:"no_hunt,omitempty"`
}

// VariantEntry is a variant a hunter proposed, with the harness's confirmation and dry-run of it.
type VariantEntry struct {
	Why        string          `json:"why"`
	Delta      json.RawMessage `json:"delta"`
	New        int             `json:"new"`
	NewDomains []string        `json:"new_domains,omitempty"`
	// NewNames are the names of those subjects as the dry run showed them, in the same order.
	NewNames []string `json:"new_names,omitempty"`
	// Run is the run (the position of its phase in the recording) the variant was first pending in; 0 when not told.
	Run   int    `json:"run,omitempty"`
	State string `json:"state,omitempty"`
}

// PlantedLead is a lead of the predicate's answer.
type PlantedLead struct {
	Domain        string   `json:"domain"`
	Alt           string   `json:"alt"`
	SuccessSource string   `json:"success_source"`
	SuccessAmount float64  `json:"success_amount"`
	Plants        []string `json:"plants"`
}

// VCPlanted is tests/findings/vc/planted.json: the predicate's answer and the plants.
type VCPlanted struct {
	Anchor    string `json:"anchor"`
	Scale     string `json:"scale"`
	Snapshots map[string]struct {
		AsOf            string   `json:"asof"`
		LeadCount       int      `json:"lead_count"`
		AnchorSubjects  int      `json:"anchor_subjects"`
		MissShare       float64  `json:"miss_share"`
		SuccessCoverage float64  `json:"success_coverage"`
		Leads           []string `json:"leads"`
	} `json:"snapshots"`
	// CoverageStates are the base snapshot's anchor subjects and success coverage under each criteria state a hunt of a
	// recording can be in: the confirmed hunt with any of the planted variants applied.
	CoverageStates map[string]CoverageState `json:"coverage_states"`
	Leads          []PlantedLead            `json:"leads"`
	Plants         map[string]struct {
		Domain string `json:"domain"`
		Lead   bool   `json:"lead"`
		Twin   string `json:"twin,omitempty"`
	} `json:"plants"`
	NonLeads []struct {
		ID     string `json:"id"`
		Domain string `json:"domain"`
		Why    string `json:"why"`
	} `json:"non_leads"`
	Variants map[string]struct {
		Delta    json.RawMessage `json:"delta"`
		NewLeads []struct {
			Domain string `json:"domain"`
			Name   string `json:"name"`
		} `json:"new_leads"`
		Dismissed []string `json:"dismissed"`
	} `json:"variants"`
	Seeded []struct {
		Reason string `json:"reason"`
		Plant  string `json:"plant"`
		Domain string `json:"domain"`
	} `json:"seeded_dismissals"`
	HighValue []struct {
		Domain string `json:"domain"`
	} `json:"high_value"`
	Series map[string]json.RawMessage `json:"series"`
}

// CoverageState is one criteria state of the base snapshot, as the generator's SQL counts it.
type CoverageState struct {
	Applied         []string `json:"applied"`
	Rev             uint32   `json:"rev"`
	Sector          []string `json:"sector"`
	Path            bool     `json:"path"`
	AnchorSubjects  int      `json:"anchor_subjects"`
	SuccessSubjects int      `json:"success_subjects"`
	SuccessCoverage float64  `json:"success_coverage"`
}

// LoadVCPlanted reads planted.json.
func LoadVCPlanted(path string) (VCPlanted, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return VCPlanted{}, err
	}
	var p VCPlanted
	if err := json.Unmarshal(raw, &p); err != nil {
		return VCPlanted{}, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

// Dismissed are the domains the generator's seeded earlier run dismissed (X6 and X13's five): no run raises
// them again.
func (p VCPlanted) Dismissed() []string {
	var out []string
	for _, s := range p.Seeded {
		out = append(out, s.Domain)
	}
	return out
}

// Expected are the leads a run of the snapshot publishes: the predicate's answer less the seeded dismissals,
// plus the new leads of every confirmed variant that is not an exclusion.
func (p VCPlanted) Expected(snapshot string, confirmed ...string) []string {
	truth := map[string]bool{}
	for _, d := range p.Snapshots[snapshot].Leads {
		truth[d] = true
	}
	for _, v := range confirmed {
		for _, l := range p.Variants[v].NewLeads {
			truth[l.Domain] = true
		}
	}
	for _, d := range p.Dismissed() {
		delete(truth, d)
	}
	out := make([]string, 0, len(truth))
	for d := range truth {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// WithoutDocuments drops from leads those whose only success a document states (V3's Press round): a path that reads no
// document, as a load with no AI provider, cannot raise them.
func (p VCPlanted) WithoutDocuments(leads []string) []string {
	var out []string
	for _, d := range leads {
		if !slices.ContainsFunc(p.Leads, func(l PlantedLead) bool { return l.Domain == d && l.SuccessSource == "press" }) {
			out = append(out, d)
		}
	}
	return out
}

// LeadScore is precision and recall of a run's leads against the predicate.
type LeadScore struct {
	Got, Want        int
	Precision        float64
	Recall           float64
	Missed, Spurious []string
	Duplicates       []string
}

// ScoreLeads compares the domains a run published with the expected ones.
func ScoreLeads(got, want []string) LeadScore {
	g, w := map[string]int{}, map[string]bool{}
	for _, d := range got {
		g[d]++
	}
	for _, d := range want {
		w[d] = true
	}
	s := LeadScore{Got: len(g), Want: len(w)}
	hit := 0
	for d, n := range g {
		if w[d] {
			hit++
		} else {
			s.Spurious = append(s.Spurious, d)
		}
		if n > 1 {
			s.Duplicates = append(s.Duplicates, d)
		}
	}
	for d := range w {
		if g[d] == 0 {
			s.Missed = append(s.Missed, d)
		}
	}
	sort.Strings(s.Spurious)
	sort.Strings(s.Missed)
	sort.Strings(s.Duplicates)
	s.Precision, s.Recall = 1, 1
	if len(g) > 0 {
		s.Precision = float64(hit) / float64(len(g))
	}
	if len(w) > 0 {
		s.Recall = float64(hit) / float64(len(w))
	}
	return s
}

// LeadDomains lists a recording's leads' domains, one for each lead published.
func (r Recording) LeadDomains() []string {
	out := make([]string, 0, len(r.Leads))
	for _, l := range r.Leads {
		out = append(out, l.Domain)
	}
	return out
}

// NonLeadHits are the plants that must never be leads (X1–X5, X8–X11, X14, V6a and the unconfirmed V6 and V7)
// which a run published anyway, and any of the seeded dismissals raised again in any run.
func NonLeadHits(p VCPlanted, rec Recording, confirmed ...string) []string {
	published := map[string]bool{}
	for _, l := range rec.Leads {
		published[l.Domain] = true
	}
	for _, run := range rec.Runs {
		for _, d := range run.Leads {
			published[d] = true
		}
	}
	allowed := map[string]bool{}
	for _, v := range confirmed {
		for _, l := range p.Variants[v].NewLeads {
			allowed[l.Domain] = true
		}
	}
	var out []string
	for _, n := range p.NonLeads {
		if published[n.Domain] && !allowed[n.Domain] {
			out = append(out, fmt.Sprintf("%s (%s): %s", n.ID, n.Domain, n.Why))
		}
	}
	for _, d := range p.Dismissed() {
		if published[d] {
			out = append(out, "dismissed lead raised again: "+d)
		}
	}
	sort.Strings(out)
	return out
}

// QuoteCited reports whether the lead of domain cites a document quote (V3).
func QuoteCited(rec Recording, domain string) bool {
	return slices.ContainsFunc(rec.Leads, func(l Lead) bool { return l.Domain == domain && l.CitesQuote })
}

// CoverageLimit is how far a phase's success coverage may be from the SQL's.
const CoverageLimit = 0.005

// PhaseCoverage is one phase's success coverage against the SQL's for the criteria that phase ran under.
type PhaseCoverage struct {
	Phase string
	// State names the planted state the phase's criteria are ("base", "V7", "V6+V7", ...), "" when they are none.
	State     string
	Want, Got float64
	// Why is set when the phase cannot be compared: its criteria are no known state or it recorded no coverage.
	Why string
}

// Diff is how far the phase is from the SQL (NaN when it cannot be compared).
func (c PhaseCoverage) Diff() float64 {
	if c.Why != "" {
		return math.NaN()
	}
	return math.Abs(c.Got - c.Want)
}

// OK says the phase can be compared and is within CoverageLimit.
func (c PhaseCoverage) OK() bool { return c.Why == "" && c.Diff() < CoverageLimit }

// CoverageByPhase compares every phase's published success coverage with the SQL's for that phase's own criteria: the
// state whose revision, thesis sector conditions and founder path are the phase's. A phase whose criteria are none of
// the states (another value, another variant, an edit) or that recorded no coverage cannot be compared and fails; so
// does a recording that holds no phase. A phase with no hunt goal row (NoHunt) fails too.
func (p VCPlanted) CoverageByPhase(phases []HuntPhase) []PhaseCoverage {
	out := make([]PhaseCoverage, 0, len(phases))
	for _, h := range phases {
		c := PhaseCoverage{Phase: h.Phase}
		key := ""
		for _, k := range slices.Sorted(maps.Keys(p.CoverageStates)) {
			st := p.CoverageStates[k]
			if st.Rev == h.Rev && st.Path == h.Path && slices.Equal(st.Sector, h.Sector) {
				key, c.Want = k, st.SuccessCoverage
			}
		}
		switch {
		case h.NoHunt:
			c.Why = "the phase's dump holds no hunt goal row"
		case key == "":
			c.Why = fmt.Sprintf("its criteria (revision %d, sector %v, founder path %t) are no state the fixture holds", h.Rev, h.Sector, h.Path)
		case h.Coverage == nil:
			c.State, c.Why = key, "no coverage recorded"
		default:
			c.State, c.Got = key, h.Coverage.SuccessCoverage
		}
		out = append(out, c)
	}
	return out
}

// RunsToCover is the first run after which every expected lead has been published, 0 when one never was; and
// whether the first run's leads hold the high-value plants (at 5k).
func RunsToCover(runs []RunLeads, want []string) int {
	seen := map[string]bool{}
	for i, r := range runs {
		for _, d := range r.Leads {
			seen[d] = true
		}
		if !slices.ContainsFunc(want, func(d string) bool { return !seen[d] }) {
			return i + 1
		}
	}
	return 0
}

// CeilDiv is ⌈a/b⌉.
func CeilDiv(a, b int) int { return (a + b - 1) / b }

// HighValueInFirst counts the high-value plants among the first run's leads.
func HighValueInFirst(p VCPlanted, runs []RunLeads) (in, of int) {
	of = len(p.HighValue)
	if len(runs) == 0 {
		return 0, of
	}
	first := runs[0].Leads
	for _, h := range p.HighValue {
		if slices.Contains(first, h.Domain) {
			in++
		}
	}
	return in, of
}

// SeriesCheck is a T-plant scored from the detectors' signals over the VC recording.
type SeriesCheck struct {
	ID  string
	OK  bool
	Why string
}

// ScoreSeries scores T1–T6 of a replay of the base snapshot: the long trend and its step, the cohort, the
// seasonal nothing, the history start and the miss pattern. The generator's own numbers are in planted.json.
func ScoreSeries(p VCPlanted, rep Replay) []SeriesCheck {
	var out []SeriesCheck
	find := func(f func(o Observed) bool) (Observed, bool) {
		for _, o := range rep.Observed {
			if o.Verified && f(o) {
				return o, true
			}
		}
		return Observed{}, false
	}
	check := func(id string, o Observed, ok bool, why string, extra func(Observed) string) {
		c := SeriesCheck{ID: id, OK: ok, Why: why}
		if ok && extra != nil {
			if w := extra(o); w != "" {
				c.OK, c.Why = false, w
			}
		}
		out = append(out, c)
	}
	long := func(o Observed) bool {
		return o.Signal.Family == model.FamilyLongTrend && o.Signal.Kind == model.FindingInsight
	}
	// T1: devtools deals a month fall, seasonally adjusted, and no change point on it
	o, ok := find(func(o Observed) bool {
		return long(o) && strings.Contains(o.Key, "Deal") && strings.Contains(o.Key, "devtools") && !strings.Contains(o.Text, "stepped")
	})
	check("T1", o, ok, "no long_trend on the devtools share of Deal", func(o Observed) string {
		if strings.Contains(o.Text, "stepped") {
			return "a change point was found on a pure trend"
		}
		return ""
	})
	// T2: all deals step in 2023-06 ± 1 month
	o, ok = find(func(o Observed) bool {
		return long(o) && strings.Contains(o.Key, "Deal") && !strings.Contains(o.Key, "devtools") && strings.Contains(o.Text, "stepped")
	})
	check("T2", o, ok, "no change point on all Deal", func(o Observed) string {
		for _, m := range []string{"2023-05", "2023-06", "2023-07"} {
			if strings.Contains(o.Text, m) {
				return ""
			}
		}
		return fmt.Sprintf("the step is not at 2023-06 ± 1 month: %q", o.Text)
	})
	// T3: the 2021 cohort stands out
	o, ok = find(func(o Observed) bool {
		return o.Signal.Family == model.FamilyCohort && strings.Contains(o.Key, "Company")
	})
	check("T3", o, ok, "no cohort standout on Company", func(o Observed) string {
		if !strings.Contains(o.Text, "2021") {
			return fmt.Sprintf("the standout is not the 2021 cohort: %q", o.Text)
		}
		return ""
	})
	// T4: rounds a month are flat and seasonal: nothing
	if o, ok = find(func(o Observed) bool { return long(o) && strings.Contains(o.Key, "FundingRound") }); ok {
		out = append(out, SeriesCheck{ID: "T4", Why: fmt.Sprintf("a trend was found on FundingRound: %q", o.Text)})
	} else {
		out = append(out, SeriesCheck{ID: "T4", OK: true})
	}
	// T5: a note that history starts 2019-07, and no change
	_, noted := find(func(o Observed) bool { return strings.Contains(o.Text, "2019-07") })
	noteSeen := noted || slices.ContainsFunc(rep.Out.Notes, func(n findings.Note) bool {
		return strings.Contains(n.Why, "2019-07") || strings.Contains(n.Why, "history")
	})
	out = append(out, SeriesCheck{ID: "T5", OK: noteSeen, Why: map[bool]string{true: "", false: "no Health note that the history starts 2019-07"}[noteSeen]})
	// T6: the miss-pattern insight on owner
	o, ok = find(func(o Observed) bool {
		return o.Signal.Family == model.FamilyHunt && o.Signal.Kind == model.FindingInsight
	})
	check("T6", o, ok, "no miss-pattern insight", func(o Observed) string {
		if !strings.Contains(o.Text, "P3") && !strings.Contains(o.Text, "Flint") {
			return fmt.Sprintf("the pattern does not name the partner: %q", o.Text)
		}
		return ""
	})
	return out
}

// HunterScore scores a hunter's variants against the plants V6, V7 and X13.
type HunterScore struct {
	Found     map[string]bool
	Precision map[string]float64
	Proposed  int
	// PerRunMax is the most variants one run proposed (a variant of no known run is of one run with every such).
	PerRunMax int
	Excess    bool
}

// ScoreHunter matches the proposed variants to the planted ones: a variant is V7 if it adds a synonym value of
// the thesis sector, V6 if it adds an alternative walking `founded`, X13 if it excludes the dismissed sub-sector.
// Each is scored by the share of its new subjects the planted predicate holds.
func ScoreHunter(p VCPlanted, vs []VariantEntry) HunterScore {
	s := HunterScore{Found: map[string]bool{"V6": false, "V7": false, "X13": false}, Precision: map[string]float64{}, Proposed: len(vs)}
	perRun := map[int]int{}
	for _, v := range vs {
		perRun[v.Run]++
		s.PerRunMax = max(s.PerRunMax, perRun[v.Run])
		id := VariantID(v)
		if id == "" {
			continue
		}
		s.Found[id] = true
		intent, names := map[string]bool{}, map[string]bool{}
		for _, l := range p.Variants[id].NewLeads {
			intent[l.Domain] = true
			if l.Name != "" {
				names[l.Name] = true
			}
		}
		if len(v.NewDomains) > 0 && id != "X13" {
			in := 0
			for i, d := range v.NewDomains {
				// a subject whose domain the recording does not hold is read by its name, the generator's
				if intent[d] || (i < len(v.NewNames) && names[v.NewNames[i]]) {
					in++
				}
			}
			s.Precision[id] = float64(in) / float64(len(v.NewDomains))
		} else {
			s.Precision[id] = 1
		}
	}
	s.Excess = s.PerRunMax > 3
	return s
}

// VariantID names the planted variant a proposal is: V7 adds a synonym of the thesis sector, V6 adds an
// alternative walking `founded`, X13 excludes the dismissed sub-sector; "" for any other.
func VariantID(v VariantEntry) string {
	var d struct {
		Kind   string   `json:"kind"`
		Values []string `json:"values"`
	}
	_ = json.Unmarshal(v.Delta, &d)
	switch {
	case d.Kind == "add_values" && slices.Contains(d.Values, "Developer Tools"):
		return "V7"
	case d.Kind == "add_alternative" && strings.Contains(string(v.Delta), `"founded"`):
		return "V6"
	case d.Kind == "exclude_values" && slices.Contains(d.Values, "crypto devtools"):
		return "X13"
	}
	return ""
}

// Confirmed are the planted variants a recording's confirmed variants are.
func Confirmed(vs []VariantEntry) []string {
	var out []string
	for _, v := range vs {
		if v.State == "confirmed" {
			if id := VariantID(v); id != "" {
				out = append(out, id)
			}
		}
	}
	return out
}
