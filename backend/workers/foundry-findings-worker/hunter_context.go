package foundryfindingsworker

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Bounds of what the hunter is told before it reads anything.
const (
	maxCategoryValues = 20
	maxCategories     = 40
	reachHops         = 2
)

// huntIn is what the hunter knows of a goal without a read: the criteria's words and what the pass counted, the miss
// pattern it found, the common values of the categorical props near the subject, the types within two hops of it,
// a profile of them from stored measures, and the variants the goal already holds.
func (rc *runCtx) huntIn(ctx context.Context, g findings.Goal, h findings.Hunt, p pass, out *huntOut, held storedVariants) (HuntIn, error) {
	in := HuntIn{
		Goal: g, Anchors: p.anchors, Leads: p.leads, SuccessCoverage: out.SuccessCoverage, Reached: out.Reached, Of: out.Of,
		Counts: map[string]uint32{"subjects_passing_match_and_an_anchor": uint32(p.anchors), "leads": uint32(p.leads)},
	}
	for _, l := range h.Criteria.Words(rc.names) {
		in.Words = append(in.Words, fmt.Sprintf("%s %s: %s", l.Role, l.Name, findings.SegmentsText(l.Segments)))
	}
	for _, f := range held.fields() {
		note := VariantNote{State: f.State.K, Why: f.Why, Words: segmentsWords(f.Words)}
		if note.State == "" {
			note.State = "pending"
		}
		in.Variants = append(in.Variants, note)
		switch {
		case f.pending():
			in.Pending = append(in.Pending, f.Fingerprint)
		case f.State.K == "dismissed":
			in.DismissedVariants = append(in.DismissedVariants, f.Fingerprint)
		}
	}
	for _, it := range rc.verified {
		c := it.v.Candidate
		if c.Goal == g.ID && c.Family == model.FamilyHunt && c.Body.Kind() == model.FindingInsight {
			in.MissPattern = append(in.MissPattern, findings.SegmentsText(c.Proof.Text.Segments(rc.names)))
		}
	}
	reach := rc.reach(h.Criteria.Subject)
	in.Reach = reach
	near := map[string]bool{}
	for _, ty := range reach {
		near[ty] = true
	}
	if err := rc.loadValues(ctx, near); err != nil {
		return HuntIn{}, err
	}
	for _, m := range rc.valueMeasures() {
		parts := findings.KeyParts(m.Key)
		if len(parts) != 3 || !near[parts[1]] || len(in.Categories) >= maxCategories {
			continue
		}
		a, ok := m.Usable()
		if !ok {
			continue
		}
		grp, err := a.Groups()
		if err != nil || grp.TotalGroups > maxCategoryValues {
			continue // a prop with many values is not a category
		}
		c := Category{Type: parts[1], Prop: parts[2]}
		for _, x := range grp.Groups {
			if !x.Null && x.Key != "" {
				c.Values = append(c.Values, x.Key)
			}
		}
		if len(c.Values) > 0 {
			in.Categories = append(in.Categories, c)
		}
	}
	for _, ty := range reach {
		if m, ok := rc.measureByKey("count|" + ty); ok {
			if a, ok := m.Usable(); ok {
				if n, err := a.Count(); err == nil {
					in.Profile = append(in.Profile, fmt.Sprintf("%s: %d records", ty, n))
				}
			}
		}
	}
	return in, nil
}

// loadValues takes the stored `values` measures of the types near the subject that this run did not measure.
func (rc *runCtx) loadValues(ctx context.Context, near map[string]bool) error {
	var need []string
	for _, p := range rc.plan.Measures {
		parts := findings.KeyParts(p.Key)
		if len(parts) != 3 || parts[0] != "values" || !near[parts[1]] {
			continue
		}
		if _, have := rc.measureByKey(p.Key); !have {
			need = append(need, p.Key)
		}
	}
	if len(need) == 0 {
		return nil
	}
	pairs, err := rc.r.db.ListFoundryFindingMeasures(ctx, rc.ont, need...)
	if err != nil {
		return fmt.Errorf("list the stored value measures: %w", err)
	}
	if rc.storedValues == nil {
		rc.storedValues = map[string]findings.Measure{}
	}
	for key, pair := range pairs {
		if m := fromRow(pair.Current, nil); m.Outcome != nil {
			rc.storedValues[key] = m
		}
	}
	return nil
}

// segmentsWords is stored segments ([{text} | {value}]) as one string.
func segmentsWords(raw json.RawMessage) string {
	var segs []struct {
		Text  *string `json:"text"`
		Value *string `json:"value"`
	}
	if json.Unmarshal(raw, &segs) != nil {
		return ""
	}
	var b strings.Builder
	for _, s := range segs {
		switch {
		case s.Text != nil:
			b.WriteString(*s.Text)
		case s.Value != nil:
			b.WriteString(*s.Value)
		}
	}
	return b.String()
}

// reach is the subject's type and the types within two links of it, by the version's link predicates.
func (rc *runCtx) reach(subject string) []string {
	seen := map[string]bool{subject: true}
	frontier := []string{subject}
	for range reachHops {
		var next []string
		for _, pred := range rc.plan.Preds {
			if pred.Kind != "link" || len(pred.TypeAtoms) != 2 {
				continue
			}
			for i, ends := range pred.TypeAtoms {
				for _, from := range frontier {
					if !slices.Contains(ends, from) {
						continue
					}
					for _, to := range pred.TypeAtoms[1-i] {
						if !seen[to] {
							seen[to] = true
							next = append(next, to)
						}
					}
				}
			}
		}
		frontier = next
	}
	out := make([]string, 0, len(seen))
	for ty := range seen {
		out = append(out, ty)
	}
	sort.Strings(out)
	return out
}

// measureByKey is this run's measure of a key, else a stored one the hunt loaded.
func (rc *runCtx) measureByKey(key string) (findings.Measure, bool) {
	if m, ok := rc.cur[key]; ok {
		return m, true
	}
	m, ok := rc.storedValues[key]
	return m, ok
}

// valueMeasures are the `values|T|P` measures this run has or stored, by key.
func (rc *runCtx) valueMeasures() []findings.Measure {
	by := map[string]findings.Measure{}
	for k, m := range rc.storedValues {
		if strings.HasPrefix(k, "values|") {
			by[k] = m
		}
	}
	for k, m := range rc.cur {
		if strings.HasPrefix(k, "values|") {
			by[k] = m
		}
	}
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]findings.Measure, len(keys))
	for i, k := range keys {
		out[i] = by[k]
	}
	return out
}
