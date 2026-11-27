package findings

import (
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// SegmentKeys are the segmented windows to plan next to the measures cur holds (§5 row 11, segment_trend): for each
// type and date prop whose five windows were measured, the five windows of each of the top five values of each
// categorical prop of the type whose `values` were measured (the same top five the detector tests, by place in
// the answer), as `segmented|<window key>|<prop>|<value>` keys the engine plans. The engine's catalogue does not
// name them: they depend on the values a load holds.
//
//	SegmentKeys(cur) // ["segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue", …]
func SegmentKeys(cur map[string]Measure) []string {
	type set struct{ ty, prop string }
	windows := map[set]map[string]bool{}
	values := map[string][]string{} // type -> categorical props measured, with groups
	groupsOf := map[string]Groups{}
	for key, m := range cur {
		if _, usable := m.Usable(); !usable {
			continue
		}
		switch m.Family {
		case model.FamilyTrend:
			if w, _, ok := windowOf(key); ok && w.segProp == "" {
				s := set{w.ty, w.prop}
				if windows[s] == nil {
					windows[s] = map[string]bool{}
				}
				windows[s][key] = true
			}
		case model.FamilyMix:
			parts := KeyParts(key)
			if len(parts) != 3 || parts[0] != "values" {
				continue
			}
			g, err := mustAnswer(m).Groups()
			if err != nil || len(g.Groups) < 2 {
				continue
			}
			values[parts[1]] = append(values[parts[1]], parts[2])
			groupsOf[key] = g
		}
	}
	sets := make([]set, 0, len(windows))
	for s, ks := range windows {
		// every window the detector reads: the current one, three before it and the year ago
		if len(ks) == 5 {
			sets = append(sets, s)
		}
	}
	slices.SortFunc(sets, func(a, b set) int { return strings.Compare(a.ty+"|"+a.prop, b.ty+"|"+b.prop) })
	var out []string
	for _, s := range sets {
		props := slices.Clone(values[s.ty])
		slices.Sort(props)
		for _, prop := range props {
			g := groupsOf["values|"+s.ty+"|"+prop]
			for i, grp := range g.Groups {
				if i >= 5 {
					break
				}
				if grp.Null || grp.Entity != nil {
					continue
				}
				for _, back := range []string{"0", "1", "2", "3", "364"} {
					window := "window|" + s.ty + "|" + s.prop + "|" + back
					if windows[s][window] {
						out = append(out, "segmented|"+escapeKey(window)+"|"+prop+"|"+escapeKey(grp.Key))
					}
				}
			}
		}
	}
	return out
}

// StatedKeys are the counts of what one source states of a type (`stated|T|S|`), the denominators a source gap
// is read against, for each source of the planned gaps (`stated|T|S|S2`). The engine's catalogue plans the gaps
// alone, and a caller names the counts.
//
//	StatedKeys(plan.Measures) // ["stated|Account|src_a|", "stated|Account|src_b|"]
func StatedKeys(planned []Planned) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range planned {
		if p.Family != model.FamilySourceGap {
			continue
		}
		parts := KeyParts(p.Key)
		if len(parts) != 4 || parts[3] == "" {
			continue
		}
		for _, src := range parts[2:4] {
			if k := "stated|" + parts[1] + "|" + src + "|"; !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	slices.Sort(out)
	return out
}
