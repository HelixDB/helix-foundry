package foundryfindingsworker

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Series units, as foundry_finding_series.unit keeps them.
const (
	unitPercent = "percent"
	unitDays    = "days"
	unitNumber  = "number"
)

func seriesUnit(u string) findings.Unit {
	switch u {
	case unitPercent:
		return findings.UnitPercent{}
	case unitDays:
		return findings.UnitDays{}
	}
	return findings.UnitNumber{}
}

// Keep ranks of a series when an ontology is at its 500 cap (lower is kept first).
const (
	rankGoal  = 0
	rankOpen  = 1
	rankHunt  = 2
	rankShare = 3
	rankRest  = 4
)

// samplesOf are the history points this run's measures add (§5): at most three a key by fixed
// pointers, none for a measure that failed, is unfilled or is skipped. Only Percent and Days
// series are drift-tested later; counts are stocks, and dated volume is long_trend's job.
func samplesOf(cur map[string]findings.Measure, plan findings.Plan, goals []findings.Goal, open map[string]bool, asOf findings.Day) []store.FoundryFindingSeriesSample {
	var out []store.FoundryFindingSeriesSample
	add := func(m findings.Measure, point, unit string, v float64, rank uint8) {
		if open[m.Identity] && rank > rankOpen {
			rank = rankOpen
		}
		out = append(out, store.FoundryFindingSeriesSample{
			Identity: m.Identity, Point: point, Family: m.Family, Unit: unit, KeepRank: rank,
			Sample: findings.Sample{Day: asOf, Value: v, Load: m.State, Basis: m.Basis, TimeDep: m.TimeDep},
		})
	}
	count := func(key string) (uint64, bool) {
		m, ok := cur[key]
		if !ok {
			return 0, false
		}
		a, ok := m.Usable()
		if !ok {
			return 0, false
		}
		n, err := a.Count()
		return n, err == nil
	}
	share := func(n, total uint64) (float64, bool) {
		if total == 0 || n > total {
			return 0, false
		}
		return float64(n) / float64(total), true
	}
	for _, m := range cur {
		a, ok := m.Usable()
		if !ok {
			continue
		}
		parts := findings.KeyParts(m.Key)
		switch m.Family {
		case model.FamilyBreaks, model.FamilyFlags, model.FamilyCoverage:
			if len(parts) < 3 || strings.HasSuffix(parts[2], ".self_loop") {
				continue
			}
			n, err := a.Count()
			total, hasTotal := count("count|" + parts[1])
			if v, ok := share(n, total); err == nil && hasTotal && ok {
				add(m, "", unitPercent, v, rankShare)
			}
		case model.FamilySourceGap:
			if len(parts) < 4 || parts[3] == "" {
				continue
			}
			n, err := a.Count()
			only, hasOnly := count("stated|" + parts[1] + "|" + parts[2] + "|")
			if v, ok := share(n, only); err == nil && hasOnly && ok {
				add(m, "", unitPercent, v, rankShare)
			}
		case model.FamilyFreshness:
			ty := m.Types
			if len(ty) == 0 {
				continue
			}
			end, ok := plan.Ends[ty[0]]
			newest, has, err := a.Newest()
			if ok && has && err == nil {
				add(m, "", unitDays, float64(end.Sub(newest.End)), rankRest)
			}
		case model.FamilyConcentration, model.FamilyHub:
			g, err := a.Groups()
			if err != nil || len(g.Groups) == 0 || g.Total == nil {
				continue
			}
			value := func(i int) (float64, bool) {
				if m.Family == model.FamilyHub {
					return float64(g.Groups[i].Count), true
				}
				if len(g.Groups[i].Values) == 0 || g.Groups[i].Values[0] == nil {
					return 0, false
				}
				return *g.Groups[i].Values[0], true
			}
			total := float64(g.Total.Count)
			if m.Family == model.FamilyConcentration {
				if len(g.Total.Values) == 0 || g.Total.Values[0] == nil {
					continue
				}
				total = *g.Total.Values[0]
			}
			if total <= 0 {
				continue
			}
			if v, ok := value(0); ok {
				add(m, "top1", unitPercent, v/total, rankShare)
			}
			if m.Family == model.FamilyConcentration && len(g.Groups) >= 5 {
				var sum float64
				whole := true
				for i := 0; i < 5; i++ {
					v, ok := value(i)
					whole = whole && ok
					sum += v
				}
				if whole {
					add(m, "top5", unitPercent, sum/total, rankShare)
				}
			}
		case model.FamilyMix:
			g, err := a.Groups()
			total, hasTotal := count("count|" + parts[1])
			if err != nil || !hasTotal || total == 0 {
				continue
			}
			for i, grp := range g.Groups {
				if i == 3 {
					break
				}
				if grp.Null {
					continue
				}
				if v, ok := share(grp.Count, total); ok {
					sum := sha256.Sum256([]byte(grp.Key))
					add(m, "g:"+hex.EncodeToString(sum[:4]), unitPercent, v, rankRest)
				}
			}
		}
	}
	for _, g := range goals {
		pl, ok := g.Planned()
		if !ok {
			continue
		}
		m, ok := cur[pl.Key]
		if !ok {
			continue
		}
		a, ok := m.Usable()
		if !ok {
			continue
		}
		metric := g.Kind.(findings.Metric)
		v, err := metric.Value(a)
		if err != nil {
			continue
		}
		add(m, "value", unitNumber, v.InexactFloat64(), rankGoal)
	}
	return out
}
