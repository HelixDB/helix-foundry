package score

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A plant is a finding (or the absence of one) the Acme generator buried in the eval snapshots: plan §14's table.
// Each is found by the family and key of the signal the detectors make, then its numbers are held to the
// generator's SQL. Every id, type, prop and number a plant expects is read from planted.json (the generator's own
// measure of the finished tables) and the eval version, never written here. The snapshot is the recording the plant
// lives in: the anchor, the week after it, or the week read under the version that maps contacts_extra.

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
	// Total picks the signal a retargeted plant must not leave published: the total the segment's change makes up.
	Total func(o Observed) bool
	// Guarded is a suppression's precondition on the recording: the data moved, under a baseline the guard holds back.
	Guarded func(r Recording) bool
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

// mentions says text names the entity id as a whole token: the engine's ids carry a one-letter prefix of their own
// ("sSUB-2003"), and SUB-20031 is another subscription.
func mentions(text, id string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9-])[a-z]?` + regexp.QuoteMeta(id) + `($|[^A-Za-z0-9-])`).MatchString(text)
}

// pct writes a fraction as the detectors word a share: a percent with one decimal, none when it is a whole number.
func pct(f float64) string { return strings.TrimSuffix(fmt.Sprintf("%.1f", 100*f), ".0") + "%" }

// group writes a count with thousands separators, as the words of a finding do.
func group(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// num writes a mean or an expected count as the words of a finding do: one decimal, none for a whole number.
func num(f float64) string { return strings.TrimSuffix(fmt.Sprintf("%.1f", f), ".0") }

func mean(xs []int) float64 {
	sum := 0
	for _, x := range xs {
		sum += x
	}
	return float64(sum) / float64(len(xs))
}

// AcmePlanted is what the scorer reads of local/acme/eval: planted.json and the eval version's links.
type AcmePlanted struct {
	plants map[string]map[string]json.RawMessage
	links  map[string]struct {
		From, To string
		Required bool
	}
}

// LoadAcmePlanted reads planted.json and eval-v1.json of dir (local/acme/eval).
func LoadAcmePlanted(dir string) (AcmePlanted, error) {
	var p AcmePlanted
	raw, err := os.ReadFile(filepath.Join(dir, "planted.json"))
	if err != nil {
		return p, err
	}
	var doc struct {
		Plants map[string]map[string]json.RawMessage `json:"plants"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return p, fmt.Errorf("planted.json: %w", err)
	}
	p.plants = doc.Plants
	raw, err = os.ReadFile(filepath.Join(dir, "eval-v1.json"))
	if err != nil {
		return p, err
	}
	var version struct {
		OntologyTOML string `json:"ontology_toml"`
	}
	if err := json.Unmarshal(raw, &version); err != nil {
		return p, fmt.Errorf("eval-v1.json: %w", err)
	}
	var ont struct {
		Links map[string]struct {
			From     string `toml:"from"`
			To       string `toml:"to"`
			Required bool   `toml:"required"`
		} `toml:"links"`
	}
	if _, err := toml.Decode(version.OntologyTOML, &ont); err != nil {
		return p, fmt.Errorf("eval-v1.json: ontology_toml: %w", err)
	}
	p.links = map[string]struct {
		From, To string
		Required bool
	}{}
	for name, l := range ont.Links {
		p.links[name] = struct {
			From, To string
			Required bool
		}{l.From, l.To, l.Required}
	}
	return p, nil
}

func (p AcmePlanted) plant(snapshot, id string, into any) error {
	raw, ok := p.plants[snapshot][id]
	if !ok {
		return fmt.Errorf("planted.json has no %s of %s", id, snapshot)
	}
	return json.Unmarshal(raw, into)
}

// Plants are P1–P7 and P9–P14; P8 is scored from published findings, P15 and P16 from the history goldens
// (ScorePublished), and P5 and P14 are written to the plan's own definition of them.
func (p AcmePlanted) Plants() ([]Plant, error) {
	var p1 struct {
		SubscriptionID string  `json:"subscription_id"`
		Share          float64 `json:"share_of_linked_invoice_amount"`
	}
	var p2 struct {
		Type, Prop, Value string
		WindowProp        string `json:"window_prop"`
		Windows           []struct {
			Overdue int `json:"overdue"`
		} `json:"windows"`
	}
	// the mix is measured over the rows a load holds (the 150 accounts, the CRM file's included), which is what the
	// product counts: the plant's own measure of the rows that have a segment is the generator's, not the load's
	var p3 struct {
		Type, Prop string
		Share      float64 `json:"loaded_enterprise_share"`
	}
	var p3a struct {
		Share float64 `json:"loaded_enterprise_share"`
	}
	var p4 struct{ Constraint string }
	var p5 struct {
		Type        string
		NewestMonth string `json:"newest_month"`
	}
	var p6 struct {
		Type   string
		Before int `json:"contacts_before"`
		After  int `json:"contacts_after_v2"`
	}
	var p7 struct {
		Type       string
		WindowProp string `json:"window_prop"`
		Segment    string `json:"segment_prop"`
		Windows    []struct {
			Ended     int            `json:"ended"`
			BySegment map[string]int `json:"by_segment"`
		} `json:"windows"`
		Share map[string]float64 `json:"share_of_delta_by_segment"`
	}
	var p9 struct {
		Type, Prop, By string
		Outlier        string `json:"outlier_plan"`
	}
	var p10 struct {
		Type, From, To string
		Current, Prior struct {
			Mean float64 `json:"mean_days"`
		}
	}
	var p11 struct {
		Type string
		Gap  int `json:"stated_by_crm_only"`
	}
	var p12 struct {
		Type, Link string
		Lacking    int
		Invoices   int
		Share      float64
	}
	var p13 struct {
		Link      string
		AccountID string  `json:"account_id"`
		Share     float64 `json:"share"`
	}
	var p14 struct{ Type, Prop string }
	for _, step := range []struct {
		snapshot, id string
		into         any
	}{{"anchor", "P1", &p1}, {"anchor", "P2", &p2}, {"anchor+7d", "P3", &p3}, {"anchor", "P3", &p3a}, {"anchor+7d", "P4", &p4},
		{"anchor", "P5", &p5}, {"anchor+7d", "P6", &p6}, {"anchor", "P7", &p7}, {"anchor", "P9", &p9}, {"anchor", "P10", &p10},
		{"anchor", "P11", &p11}, {"anchor", "P12", &p12}, {"anchor", "P13", &p13}, {"anchor", "P14", &p14}} {
		if err := p.plant(step.snapshot, step.id, step.into); err != nil {
			return nil, err
		}
	}
	if len(p2.Windows) < 2 || len(p7.Windows) < 2 {
		return nil, fmt.Errorf("planted.json: P2 and P7 need a current window and prior ones")
	}
	// a segmented key is `segmented|<escaped window key>|<prop>|<value>`: the window of a date prop of a type, narrowed
	segmented := func(o Observed, ty, dateProp, prop, value string) bool {
		k, ok := findings.ParseSegmented(o.Key)
		return o.Signal.Family == model.FamilySegmentTrend && o.Signal.Kind == model.FindingChange && ok &&
			k.Of == "window|"+ty+"|"+dateProp && k.Prop == prop && k.Value == value
	}
	// the segment that carries the change of P7 (share of the delta 1)
	segment := ""
	for s, share := range p7.Share {
		if share > p7.Share[segment] {
			segment = s
		}
	}
	prior := func(f func(i int) int, n int) float64 {
		var xs []int
		for i := 1; i < n; i++ {
			xs = append(xs, f(i))
		}
		return mean(xs)
	}
	p2Expected := prior(func(i int) int { return p2.Windows[i].Overdue }, len(p2.Windows))
	p7Expected := prior(func(i int) int { return p7.Windows[i].BySegment[segment] }, len(p7.Windows))
	// P12 is a required link's lacking subjects: the breaks report it and the coverage family leaves it to them
	// (plan §5 row 6, "deduped with `<l>.required` breaks")
	p12Family, p12Key := model.FamilyCoverage, "lacks|"+p12.Type+"|"+p12.Link+"|"
	if p.links[p12.Link].Required {
		p12Family, p12Key = model.FamilyBreaks, "breaks|"+p12.Type+"|"+p12.Link+".required"
	}
	hub := p.links[p13.Link]
	contactCount := func(raw json.RawMessage) int {
		var a struct {
			Result struct {
				Count int `json:"count"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &a) != nil {
			return -1
		}
		return a.Result.Count
	}
	return []Plant{
		{ID: "P1", Expect: ExpectFound, Snapshot: "anchor", Recall: true,
			Numbers: []string{pct(p1.Share)},
			Match: func(o Observed) bool {
				// the subscription is the grain of invoice_for (plan: one Account holds 38%; the link ends at Subscription)
				return isKey(o, model.FamilyConcentration, model.FindingInsight, "share|Invoice|amount_usd|invoice_for:out:Subscription|entity") &&
					!strings.HasSuffix(o.Key, "|top5") && mentions(o.Text, p1.SubscriptionID)
			}},
		{ID: "P2", Expect: ExpectFound, Snapshot: "anchor", Recall: true,
			Numbers: []string{fmt.Sprintf("%d in 30 days against %s expected", p2.Windows[0].Overdue, num(p2Expected))},
			Match:   func(o Observed) bool { return segmented(o, p2.Type, p2.WindowProp, p2.Prop, p2.Value) }},
		{ID: "P3", Expect: ExpectFound, Snapshot: "anchor+7d", Recall: true,
			Numbers: []string{"Enterprise", "from " + pct(p3a.Share) + " to " + pct(p3.Share), strings.TrimSuffix(fmt.Sprintf("%.1f", 100*(p3.Share-p3a.Share)), ".0") + " pp"},
			Match: func(o Observed) bool {
				return isKey(o, model.FamilyMix, model.FindingChange, "values|"+p3.Type+"|"+p3.Prop)
			}},
		{ID: "P4", Expect: ExpectFound, Snapshot: "anchor+7d", Recall: true,
			Match: func(o Observed) bool { return isKey(o, model.FamilyBreaks, model.FindingChange, p4.Constraint) }},
		// P5 fires on the week's load against the anchor's baseline, whose newest month was still within 30 days
		{ID: "P5", Expect: ExpectFound, Snapshot: "anchor+7d", Recall: true, Numbers: []string{p5.NewestMonth},
			Match: func(o Observed) bool { return isKey(o, model.FamilyFreshness, model.FindingInsight, p5.Type) }},
		{ID: "P6", Expect: ExpectSuppressed, Snapshot: "anchor+7d.v2",
			Match: func(o Observed) bool {
				return o.Signal.Family == model.FamilyVolume && strings.Contains(o.Key, "|"+p6.Type)
			},
			// the count jumped by the data the new version maps, and its baseline was measured under the old one
			Guarded: func(r Recording) bool {
				return slices.ContainsFunc(r.Measures, func(m RecMeasure) bool {
					return m.Family == model.FamilyVolume && slices.Contains(m.Types, p6.Type) && m.Base != nil &&
						contactCount(m.Answer) == p6.After && contactCount(m.Base.Answer) == p6.Before && m.Base.VersionID != cmpOr(m.VersionID, r.Version)
				})
			}},
		{ID: "P7", Expect: ExpectRetargeted, Snapshot: "anchor",
			Numbers: []string{fmt.Sprintf("%d in 30 days against %s expected", p7.Windows[0].BySegment[segment], num(p7Expected))},
			Match:   func(o Observed) bool { return segmented(o, p7.Type, p7.WindowProp, p7.Segment, segment) },
			Total: func(o Observed) bool {
				return o.Signal.Family == model.FamilyTrend && strings.Contains(o.Key, p7.Type+"|"+p7.WindowProp)
			}},
		{ID: "P9", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{p9.Outlier},
			Match: func(o Observed) bool {
				return isKey(o, model.FamilyOutlier, model.FindingInsight, "spread|"+p9.Type+"|"+p9.Prop+"|"+p9.By)
			}},
		{ID: "P10", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{num(p10.Current.Mean), num(p10.Prior.Mean)},
			Match: func(o Observed) bool {
				return isKey(o, model.FamilyCycleTime, model.FindingChange, "span|"+p10.Type+"|"+p10.From+"|"+p10.To)
			}},
		{ID: "P11", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{strconv.Itoa(p11.Gap)},
			Match: func(o Observed) bool {
				return isKey(o, model.FamilySourceGap, model.FindingInsight, "stated|"+p11.Type+"|")
			}},
		{ID: "P12", Expect: ExpectFound, Snapshot: "anchor", Recall: true,
			Numbers: []string{strconv.Itoa(p12.Lacking), pct(p12.Share), group(p12.Invoices)},
			Match: func(o Observed) bool {
				return isKey(o, p12Family, model.FindingInsight, p12Key)
			}},
		{ID: "P13", Expect: ExpectFound, Snapshot: "anchor", Recall: true, Numbers: []string{pct(p13.Share)},
			Match: func(o Observed) bool {
				// the hub is the link's far end: degree|<hub type>|<link>|in|<the type that holds the links>
				return isKey(o, model.FamilyHub, model.FindingInsight, "degree|"+hub.To+"|"+p13.Link+"|in|"+hub.From) && mentions(o.Text, p13.AccountID)
			}},
		{ID: "P14", Expect: ExpectFound, Snapshot: "anchor",
			Match: func(o Observed) bool {
				// the one raw volume trend of a type is on the date prop that dates most of its entities
				return o.Signal.Family == model.FamilyLongTrend && o.Signal.Kind == model.FindingInsight &&
					o.Key == "series|"+p14.Type+"|"+p14.Prop+"|count" && strings.Contains(o.Text, "risen")
			}},
	}, nil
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
// another snapshot is skipped. A found plant needs one verified finding that carries every one of its numbers.
func ScorePlants(plants []Plant, snapshot string, rep Replay) (results []PlantResult, unexplained []string) {
	explained := map[int]bool{}
	for _, p := range plants {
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
		// the first verified finding that carries every number, or why none does
		carrying := func() (Observed, string) {
			for _, o := range verified {
				if !slices.ContainsFunc(p.Numbers, func(n string) bool { return !strings.Contains(o.Text, n) }) {
					return o, ""
				}
			}
			for _, n := range p.Numbers {
				if !strings.Contains(verified[0].Text, n) {
					return Observed{}, fmt.Sprintf("its text %q lacks %q", verified[0].Text, n)
				}
			}
			return Observed{}, "no finding carries all of its numbers"
		}
		switch p.Expect {
		case ExpectFound:
			switch {
			case len(hits) == 0:
				r.Why = "no signal of the family and key"
			case len(verified) == 0:
				r.Why = "the gate rejected it: " + rejection(hits[0])
			default:
				_, r.Why = carrying()
				r.OK = r.Why == ""
			}
		case ExpectSuppressed:
			// a suppression is only shown when the count jumped against a baseline the guard held it back against
			guarded := p.Guarded != nil && p.Guarded(rep.Rec)
			r.OK = len(hits) == 0 && guarded
			switch {
			case len(hits) > 0:
				r.Why = fmt.Sprintf("%d finding(s) made: %q", len(hits), hits[0].Text)
			case !guarded:
				r.Why = "the recording does not hold the jump over a baseline of another version, so nothing was suppressed"
			}
		case ExpectRetargeted:
			// the segment's own finding publishes and the total's window trend does not
			total := slices.ContainsFunc(rep.Observed, p.Total)
			switch {
			case len(verified) == 0:
				r.Why = "no finding on the segment"
			case total:
				r.Why = "the total's own trend was published as well"
			default:
				_, r.Why = carrying()
			}
			r.OK = r.Why == ""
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

// PlantTexts splits the words of a snapshot's verified findings by the plant each is a signal of; the rest are the
// findings no plant says anything of, whose use only a person can judge.
func PlantTexts(plants []Plant, snapshot string, rep Replay) (byPlant map[string][]string, other []string) {
	byPlant = map[string][]string{}
	for _, o := range rep.Observed {
		if !o.Verified {
			continue
		}
		explained := false
		for _, p := range plants {
			if p.Snapshot == snapshot && p.Expect != ExpectSuppressed && p.Match(o) {
				byPlant[p.ID] = append(byPlant[p.ID], o.Text)
				explained = true
			}
		}
		if !explained {
			other = append(other, o.Text)
		}
	}
	return byPlant, other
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
	added := map[string]bool{}
	for _, other := range reloads[1:] {
		for _, fp := range other {
			if !first[fp] {
				added[fp] = true
			}
		}
	}
	changed += len(added)
	return float64(changed) / float64(len(first))
}

// renewalRule is the predicate P8's decision rests on and its removal flips end.
const renewalRule = "derived:renewal_due"

// ScorePublished scores P8, the gate: among the findings a stack run published, a decision that names `renewal_due`
// in its words or is of family flags, with at least one verified removal flip that ends the derived rule renewal_due
// and an explain read of that rule behind a claim it rests on. P15 and P16 need 50 daily loads, which the history
// goldens replay (TestHistoryGolden), not a stack.
//
// The plan's P8 row (§14 line 1407) is "contact at-risk renewals" on `renewal_due` + explain + a verified removal
// flip. The gate is the conjunction of what both earlier rules asked (words or family) and what the flips and the
// proof show (the rule), so it passes only what each of them passed. A recording made before the dump held a
// decision's flips' predicates or its proof has none, and scores false. PublishedReadings are the plan's two other
// readings, reported beside it.
func ScorePublished(pub []Published) []PlantResult {
	p8 := PlantResult{ID: "P8", Expect: ExpectFound, Why: "no decision"}
	for _, d := range pub {
		if d.Kind != "decision" {
			continue
		}
		switch {
		case !strings.Contains(d.Text, "renewal_due") && d.Family != "flags":
			p8.Why = "no decision names renewal_due or is of family flags"
		case !slices.Contains(d.FlipPreds, renewalRule):
			p8.Why = "no verified removal flip of a decision ends renewal_due"
		case !slices.Contains(d.ExplainPreds, renewalRule):
			p8.Why = "no explain read of renewal_due behind a claim the decision rests on"
		default:
			p8.Matched, p8.OK, p8.Why = d.FlipsVerified, true, ""
			return []PlantResult{p8}
		}
	}
	return []PlantResult{p8}
}

// PublishedReadings are P8 read the two other ways the plan words it, which the gate does not count:
//   - §15 line 1525, "P8 found as a decision with >= 1 Verified flip": a decision with a verified removal flip (§6 gate
//     step 9: a removal whose impact read shows the predicate lost is "Verified"), whatever it rests on;
//   - §14 line 1407, "on `renewal_due` + explain + a verified removal flip": a decision whose proof holds an explain
//     read of renewal_due behind a claim it rests on and that has a verified removal flip ending it, whatever its
//     words and family.
func PublishedReadings(pub []Published) (flip, rule PlantResult) {
	flip = PlantResult{ID: "P8", Expect: ExpectFound, Why: "no decision with a verified flip"}
	rule = PlantResult{ID: "P8", Expect: ExpectFound, Why: "no decision"}
	for _, d := range pub {
		if d.Kind != "decision" {
			continue
		}
		if d.FlipsVerified >= 1 && !flip.OK {
			flip.Matched, flip.OK, flip.Why = d.FlipsVerified, true, ""
		}
		switch {
		case rule.OK:
		case !slices.Contains(d.FlipPreds, renewalRule):
			rule.Why = "no verified removal flip of a decision ends renewal_due"
		case !slices.Contains(d.ExplainPreds, renewalRule):
			rule.Why = "no explain read of renewal_due behind a claim the decision rests on"
		default:
			rule.Matched, rule.OK, rule.Why = d.FlipsVerified, true, ""
		}
	}
	return flip, rule
}
