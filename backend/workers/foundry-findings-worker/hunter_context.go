package foundryfindingsworker

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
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
		if err != nil {
			continue
		}
		c := Category{Type: parts[1], Prop: parts[2]}
		var held, nulls uint64
		for _, x := range grp.Groups {
			if x.Null {
				nulls += x.Count
			} else if x.Key != "" {
				c.Values = append(c.Values, x.Key)
				held += x.Count
			}
		}
		if grp.TotalGroups > uint64(len(grp.Groups)) {
			c.More = int(grp.TotalGroups) - len(grp.Groups)
		}
		// a prop with more values than a measure keeps is a category when its common values hold most of its rows
		// (spellings of a sector), and not when each row has its own (a name, a domain)
		if c.More > 0 && !rc.mostlyCommon(parts[1], held, nulls) {
			continue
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

// mostlyCommon says the values a type's prop shows hold at least 80% of the rows that have the prop (those of the
// type, less nulls); without the type's count it cannot say.
func (rc *runCtx) mostlyCommon(ty string, held, nulls uint64) bool {
	m, ok := rc.measureByKey("count|" + ty)
	if !ok {
		return false
	}
	a, ok := m.Usable()
	if !ok {
		return false
	}
	n, err := a.Count()
	if err != nil || uint64(n) <= nulls {
		return false
	}
	return held*5 >= (uint64(n)-nulls)*4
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

// maxMatchSubjects is how many of a pass's subjects are read to find what dismissed leads matched on.
const maxMatchSubjects = 1000

// dismissedLeads is the goal's dismissed leads as the hunter is told of them: why, and for the ones whose subject the
// pass screened, the values of the props its Match conditions test ("sector: <value>"). A dismissed lead keeps only
// the hash of its identity (plan §3), so the values are read again: the screened subjects are read in pages of a
// hundred, their identity hashed as a lead's is, and those whose hash is a dismissed lead's say what they match on.
// The pass's reads are the same load's, and count in the hunter's request budget. A read that fails, or that the budget
// refuses, leaves the leads with their reason only.
func (rc *runCtx) dismissedLeads(ctx context.Context, h findings.Hunt, subjects []string, ex []model.FoundryLeadExclusion, dry *dryRunner) ([]DismissedLead, error) {
	out := make([]DismissedLead, len(ex))
	at := map[string][]int{}
	for i, e := range ex {
		out[i] = DismissedLead{Reason: string(e.Reason)}
		at[hex.EncodeToString(e.SubjectHash)] = append(at[hex.EncodeToString(e.SubjectHash)], i)
	}
	crit := h.Criteria
	var props []string
	for _, c := range crit.Conditions() {
		if c.Role == findings.RoleMatch && c.At.Step == -1 && c.Type == crit.Subject && !slices.Contains(props, c.Prop) && len(props) < 4 {
			props = append(props, c.Prop)
		}
	}
	if len(ex) == 0 || len(props) == 0 || len(subjects) == 0 {
		return out, nil
	}
	columns := []map[string]any{{"at": 0, "prop": nil}}
	orderBy := props[0]
	if crit.Identity != nil {
		columns = append(columns, map[string]any{"at": 0, "prop": *crit.Identity})
		orderBy = *crit.Identity
	}
	for _, p := range props {
		columns = append(columns, map[string]any{"at": 0, "prop": p})
	}
	subjects = subjects[:min(len(subjects), maxMatchSubjects)]
	var items []json.RawMessage
	for page := range slices.Chunk(subjects, findings.ScreenPage) {
		items = append(items, jsonOf(map[string]any{"query": map[string]any{
			"start": map[string]any{"type": crit.Subject, "where": []any{}, "ids": page, "text": nil}, "steps": []any{}, "filters": []any{},
			"return": map[string]any{"rows": map[string]any{"columns": columns, "limit": findings.ScreenPage, "order_by": map[string]any{"at": 0, "prop": orderBy, "desc": true}}},
		}}))
	}
	res, err := dry.read(ctx, items)
	var re *ReadError
	switch {
	case errors.Is(err, ErrStale):
		return nil, ErrStale
	case errors.As(err, &re) && (re.Why == ReadPaused || re.Why == ReadBusy):
		return nil, rc.stopFor(err)
	case err != nil:
		return out, nil
	}
	first := len(columns) - len(props)
	for _, o := range res {
		a, ok := o.(findings.Answered)
		if !ok {
			continue
		}
		rows, _, err := a.Rows()
		if err != nil {
			continue
		}
		for _, row := range rows {
			if len(row) != len(columns) {
				continue
			}
			var identity string
			if crit.Identity != nil {
				var s string
				if json.Unmarshal(row[1], &s) != nil || strings.TrimSpace(s) == "" {
					continue
				}
				identity = findings.NormalizeIdentity(s)
			} else {
				var e findings.EntityRef
				if json.Unmarshal(row[0], &e) != nil {
					continue
				}
				identity = e.ID
			}
			for _, i := range at[hex.EncodeToString(store.FoundrySubjectHash(crit.Subject, identity))] {
				for j, p := range props {
					var v string
					if json.Unmarshal(row[first+j], &v) == nil && v != "" {
						out[i].Match = append(out[i].Match, p+": "+v)
					}
				}
			}
		}
	}
	return out, nil
}
