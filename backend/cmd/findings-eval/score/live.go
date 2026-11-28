package score

import (
	"slices"
	"strconv"
	"strings"
)

// isLive says a finding the stack published is still in the product's set: open, not stale or dismissed.
func (p Published) isLive() bool { return p.Status != "stale" && p.Status != "dismissed" }

// LivePlants says, by id, which plants of a snapshot are also in the findings the stack published for it: a live
// finding that carries every one of the plant's numbers. The dump holds no identity of a published finding, so a
// plant with no number to look for is left out. Informational: the gates score the replay.
func LivePlants(plants []Plant, snapshot string, pub []Published) map[string]bool {
	out := map[string]bool{}
	for _, p := range plants {
		if p.Snapshot != snapshot || len(p.Numbers) == 0 {
			continue
		}
		out[p.ID] = slices.ContainsFunc(pub, func(f Published) bool {
			return f.isLive() && !slices.ContainsFunc(p.Numbers, func(n string) bool { return !strings.Contains(f.Text, n) })
		})
	}
	return out
}

// LiveSeries says which of T1, T2, T3, T5 and T6 are also in the findings the stack published, by the words ScoreSeries
// reads them by. T4 asks for nothing and is left out.
func LiveSeries(pub []Published) map[string]bool {
	has := func(f func(p Published) bool) bool {
		return slices.ContainsFunc(pub, func(p Published) bool { return p.isLive() && f(p) })
	}
	return map[string]bool{
		"T1": has(func(p Published) bool {
			return p.Family == "long_trend" && strings.Contains(p.Text, "devtools") && !strings.Contains(p.Text, "stepped")
		}),
		"T2": has(func(p Published) bool {
			return p.Family == "long_trend" && strings.Contains(p.Text, "stepped") &&
				(strings.Contains(p.Text, "2023-05") || strings.Contains(p.Text, "2023-06") || strings.Contains(p.Text, "2023-07"))
		}),
		"T3": has(func(p Published) bool { return p.Family == "cohort" && strings.Contains(p.Text, "2021") }),
		"T5": has(func(p Published) bool { return strings.Contains(p.Text, "2019-07") }),
		"T6": has(func(p Published) bool {
			return p.Family == "hunt" && p.Kind == "insight" && (strings.Contains(p.Text, "P3") || strings.Contains(p.Text, "Flint"))
		}),
	}
}

// LiveShare writes how many of the ids the map holds are live, as "n/m" (empty when it holds none), and the ids that are not.
func LiveShare(live map[string]bool, ids []string) (share string, missing []string) {
	n, of := 0, 0
	for _, id := range ids {
		v, ok := live[id]
		if !ok {
			continue
		}
		of++
		if v {
			n++
		} else {
			missing = append(missing, id)
		}
	}
	if of == 0 {
		return "", nil
	}
	return strconv.Itoa(n) + "/" + strconv.Itoa(of), missing
}
