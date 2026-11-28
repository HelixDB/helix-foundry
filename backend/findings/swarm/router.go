package swarm

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Routing (§6): code decides which agent sees which signals.
const (
	// TriggerNovelty is the novelty one publishable signal must reach for a swarm run to be due.
	TriggerNovelty = 0.6
	// MaxAgents is the most agents of a run, MaxGoalLenses of them goal lenses, MaxSignals the signals each sees.
	MaxAgents     = 6
	MaxGoalLenses = 3
	MaxSignals    = 3
)

// Lens is one agent's brief: its name (the origin's lens), the goal it serves, the families it may write
// about when no signal anchors it, and the signals it was routed.
type Lens struct {
	Name     string
	Goal     *findings.Goal
	Families []model.FindingFamily
	Signals  []findings.Signal
}

// Scored is a publishable signal with the novelty its score gave it.
type Scored struct {
	Signal  findings.Signal
	Novelty float64
}

var (
	riskFamilies        = []model.FindingFamily{model.FamilyBreaks, model.FamilyFlags, model.FamilyFreshness, model.FamilyCoverage, model.FamilySourceGap}
	anomalyFamilies     = []model.FindingFamily{model.FamilyTrend, model.FamilyOutlier, model.FamilyCycleTime, model.FamilySegmentTrend}
	opportunityFamilies = []model.FindingFamily{model.FamilyMix, model.FamilyConcentration, model.FamilyHub}
)

// Triggered says a swarm run is due: at least one signal is novel (a new or resurfaced one). The worker also
// requires AI to be allowed, room under the month's cap and no swarm in the last day.
//
//	Triggered([]Scored{{Signal: s, Novelty: 1}}) // true
func Triggered(in []Scored) bool {
	return slices.ContainsFunc(in, func(s Scored) bool { return s.Novelty >= TriggerNovelty })
}

// Route makes the run's lenses: one per active metric goal (at most three) on the signals touching its
// metric's types and props, then risk, anomaly and opportunity on the families they own, at most six agents
// and three signals each, the most novel and the largest first. A lens with no signal is not made. A signal
// reaches every lens it fits.
func Route(in []Scored, goals []findings.Goal) []Lens {
	ranked := slices.Clone(in)
	slices.SortStableFunc(ranked, func(a, b Scored) int {
		return cmp.Or(cmp.Compare(b.Novelty, a.Novelty), cmp.Compare(b.Signal.Magnitude, a.Signal.Magnitude),
			cmp.Compare(string(a.Signal.ID()), string(b.Signal.ID())))
	})
	pick := func(keep func(findings.Signal) bool) []findings.Signal {
		var out []findings.Signal
		for _, s := range ranked {
			if keep(s.Signal) && len(out) < MaxSignals {
				out = append(out, s.Signal)
			}
		}
		return out
	}
	var lenses []Lens
	gs := slices.Clone(goals)
	slices.SortFunc(gs, func(a, b findings.Goal) int { return cmp.Compare(a.ID, b.ID) })
	for _, g := range gs {
		m, ok := g.Kind.(findings.Metric)
		if !ok || g.Status != findings.GoalActive || len(lenses) >= MaxGoalLenses {
			continue
		}
		touched := metricNames(m.Query)
		sigs := pick(func(s findings.Signal) bool { return touches(s, touched) })
		if len(sigs) > 0 {
			lenses = append(lenses, Lens{Name: "goal:" + string(g.ID), Goal: &g, Families: goalFamilies(), Signals: sigs})
		}
	}
	for _, l := range []struct {
		name string
		fams []model.FindingFamily
	}{{"risk", riskFamilies}, {"anomaly", anomalyFamilies}, {"opportunity", opportunityFamilies}} {
		sigs := pick(func(s findings.Signal) bool { return slices.Contains(l.fams, s.Family) })
		if len(sigs) > 0 && len(lenses) < MaxAgents {
			lenses = append(lenses, Lens{Name: l.name, Families: l.fams, Signals: sigs})
		}
	}
	return lenses
}

// goalFamilies are the families a goal lens may write about unanchored: every detector family.
func goalFamilies() []model.FindingFamily {
	return slices.DeleteFunc(slices.Clone(model.FindingFamilies), func(f model.FindingFamily) bool { return f == model.FamilyHunt })
}

// metricNames are the types and props a goal's metric query names: its start type, its steps' types and every
// `prop` in it.
func metricNames(query json.RawMessage) map[string]bool {
	names := map[string]bool{}
	var visit func(v any, key string)
	visit = func(v any, key string) {
		switch v := v.(type) {
		case map[string]any:
			if s, ok := v["type"].(string); ok && key == "start" {
				names[s] = true
			}
			if s, ok := v["to"].(string); ok {
				names[s] = true
			}
			if s, ok := v["prop"].(string); ok {
				names[s] = true
			}
			for k, e := range v {
				visit(e, k)
			}
		case []any:
			for _, e := range v {
				visit(e, key)
			}
		}
	}
	var doc any
	if json.Unmarshal(query, &doc) == nil {
		visit(doc, "")
	}
	return names
}

// touches says a signal's identity (a measure key: kind, type, prop, a link path …) names one of the metric's types or
// props. A segmented key is read the way it was written: the key it narrows, and the prop it narrows by; its value is
// data, so it never counts. A link path `link:dir:Type` is its three names.
func touches(s findings.Signal, names map[string]bool) bool {
	for _, id := range s.Identities {
		key, prop := id, ""
		if strings.HasPrefix(id, "segmented|") {
			seg, ok := findings.ParseSegmented(id)
			if !ok {
				continue
			}
			key, prop = seg.Of, seg.Prop
		}
		if prop != "" && names[prop] {
			return true
		}
		for _, part := range findings.KeyParts(key)[1:] {
			if slices.ContainsFunc(strings.Split(part, ":"), func(name string) bool { return names[name] }) {
				return true
			}
		}
	}
	return false
}
