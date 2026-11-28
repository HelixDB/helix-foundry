package findings

import (
	"maps"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// SegmentKeys are the segmented measures to plan next to the measures cur holds, as `segmented|<key>|<prop>|<value>`
// keys the engine plans. The engine's catalogue does not name them: they depend on the values a load holds. For
// each categorical prop of a type whose `values` were measured, the top five values (by place in the answer, the
// same the detector tests):
//
//   - windows: for each type and date prop whose five windows were measured, the five windows of each value
//     (§5 row 11, segment_trend);
//
//   - series: the type's volume series (the raw count series that carries its volume trend), tested as the value's
//     share of the total (§5 row 15, long_trend). Types come by the entities their volume series dates, props by name.
//
//     windows, series := SegmentKeys(cur)
//     // windows: ["segmented|window%7CInvoice%7Cissued_on%7C0|status|overdue", …]
//     // series:  ["segmented|series%7CInvoice%7Cissued_on%7Cmonth%7Ccount|status|overdue", …]
func SegmentKeys(cur map[string]Measure) (windows, series []string) {
	type set struct{ ty, prop string }
	inWindows := map[set]map[string]bool{}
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
				if inWindows[s] == nil {
					inWindows[s] = map[string]bool{}
				}
				inWindows[s][key] = true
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
	sets := make([]set, 0, len(inWindows))
	for s, ks := range inWindows {
		// every window the detector reads: the current one, three before it and the year ago
		if len(ks) == 5 {
			sets = append(sets, s)
		}
	}
	slices.SortFunc(sets, func(a, b set) int { return strings.Compare(a.ty+"|"+a.prop, b.ty+"|"+b.prop) })
	// top are the values of a type's prop that are segmented: the top five of the answer that name something.
	top := func(ty, prop string) []string {
		var out []string
		for i, grp := range groupsOf["values|"+ty+"|"+prop].Groups {
			if i >= 5 {
				break
			}
			if !grp.Null && grp.Entity == nil {
				out = append(out, grp.Key)
			}
		}
		return out
	}
	for _, s := range sets {
		props := slices.Clone(values[s.ty])
		slices.Sort(props)
		for _, prop := range props {
			for _, value := range top(s.ty, prop) {
				for _, back := range []string{"0", "1", "2", "3", "364"} {
					window := "window|" + s.ty + "|" + s.prop + "|" + back
					if inWindows[s][window] {
						windows = append(windows, "segmented|"+escapeKey(window)+"|"+prop+"|"+escapeKey(value))
					}
				}
			}
		}
	}
	volume := slices.SortedFunc(maps.Values(rawRanks(slices.Collect(maps.Values(cur)))), func(a, b rawRank) int {
		switch {
		case a.outranks(b):
			return -1
		case b.outranks(a):
			return 1
		}
		return 0
	})
	done := map[string]bool{}
	for _, r := range volume {
		if done[r.ty] {
			continue
		}
		done[r.ty] = true
		props := slices.Clone(values[r.ty])
		slices.Sort(props)
		for _, prop := range props {
			for _, value := range top(r.ty, prop) {
				series = append(series, "segmented|"+escapeKey(r.key)+"|"+prop+"|"+escapeKey(value))
			}
		}
	}
	return windows, series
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
