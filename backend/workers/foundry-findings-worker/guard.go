package foundryfindingsworker

import (
	"context"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
)

// LoadSources is what the source-change guard reads of a load: the sources that filled it, and whether that can be
// told. Tables are the ids of the table sources (ontologyagent.TableSourceID), Sets the document sets in a canonical
// order, so two loads are compared by value.
type LoadSources struct {
	Tables []string
	Sets   []string
	// Enrichment says People enrichment was applied.
	Enrichment bool
	// Unknown says the inputs cannot be told (no marker, or no generation naming the tables).
	Unknown bool
}

// SourcesOf is the guard's view of a load's inputs.
func SourcesOf(in access.Inputs) LoadSources {
	out := LoadSources{Enrichment: in.Enrichment, Unknown: in.Unknown}
	for _, t := range in.Tables {
		out.Tables = append(out.Tables, ontologyagent.TableSourceID(t.ConnectorID, t.Table))
	}
	for _, s := range sortedSets(in.Sets) {
		out.Sets = append(out.Sets, s.ConnectorID+"\x00"+s.SetID)
	}
	return out
}

// ChangedTypes are the types whose change signals the source-change guard holds back, between a baseline
// load's inputs and the current load's: a source added to or taken from those that fill the type (its
// tables, or the document sets of one filled by documents), People enrichment applied or not. fills are the
// sources that fill each type, as the engine plans them. Inputs that cannot be told on one side only change
// every type; on both sides there is nothing to compare.
func ChangedTypes(fills map[string][]string, cur, base LoadSources) map[string]bool {
	out := map[string]bool{}
	if cur.Unknown && base.Unknown {
		return out
	}
	all := cur.Unknown != base.Unknown || cur.Enrichment != base.Enrichment
	sameSets := slices.Equal(cur.Sets, base.Sets)
	for ty, sources := range fills {
		for _, src := range sources {
			curT, baseT := slices.Contains(cur.Tables, src), slices.Contains(base.Tables, src)
			switch {
			case !curT && !baseT:
				// not a table: a document set fills it, and the sets are compared as a whole
				if !sameSets {
					out[ty] = true
				}
			case curT != baseT:
				out[ty] = true
			}
		}
		if all {
			out[ty] = true
		}
	}
	return out
}

func sortedSets(s []access.SetRef) []access.SetRef {
	out := slices.Clone(s)
	slices.SortFunc(out, func(a, b access.SetRef) int {
		if a.SetID != b.SetID {
			return compareStrings(a.SetID, b.SetID)
		}
		return compareStrings(a.ConnectorID, b.ConnectorID)
	})
	return out
}

// UnfinishedTypes are the types a table source of the load that has not synced fills: what it holds is not all of
// it yet. synced are the ids of the sources that have.
func UnfinishedTypes(fills map[string][]string, cur LoadSources, synced map[string]bool) map[string]bool {
	out := map[string]bool{}
	for ty, sources := range fills {
		for _, src := range sources {
			if slices.Contains(cur.Tables, src) && !synced[src] {
				out[ty] = true
			}
		}
	}
	return out
}

// MappingChanged says the baseline of a measure was asked with another mapping than the measure now (plan §5:
// `Planned.basis` differs for the same identity). A version that moved says nothing by itself: the basis is a
// hash of the query, so it moves when the mapping changes what is asked, and the inputs guard covers sources
// that came or went. A baseline without a basis (a row from before it was kept) cannot be compared, and is no
// evidence of a change. A baseline held from a finding's proof takes the current basis (see holdRecorded), so
// it is never a change by this rule.
func MappingChanged(base, cur findings.Measure) bool {
	return base.Basis != "" && base.Basis != cur.Basis
}

// guardTypes marks the types of this run's measures whose change signals the source-change guard holds back:
// a baseline whose mapping changed (another basis), on a load whose inputs for the type differ, or filled by a
// source that has not finished its first sync.
func (rc *runCtx) guardTypes(ctx context.Context) error {
	rc.holdRecorded() // the baselines the guard compares are the ones detection holds the findings against
	rc.changed = map[string]bool{}
	loads := map[string]bool{}
	for key, m := range rc.cur {
		b, ok := rc.base[key]
		if !ok {
			continue
		}
		if MappingChanged(b, m) {
			for _, t := range m.Types {
				rc.changed[t] = true
			}
		}
		if b.State.LoadID != "" && b.State.LoadID != rc.state.LoadID {
			loads[b.State.LoadID] = true
		}
	}
	ids := append([]string{rc.state.LoadID}, sortedKeys(loads)...)
	inputs, err := rc.r.db.ListFoundryLoadInputs(ctx, rc.ws, ids)
	if err != nil {
		return fmt.Errorf("read the loads' inputs: %w", err)
	}
	cur, haveCur := inputs[rc.state.LoadID]
	if !haveCur {
		return nil
	}
	curSources := SourcesOf(cur.Inputs)
	synced := map[string]bool{}
	for src := range rc.syncs {
		synced[src] = true
	}
	for t := range UnfinishedTypes(rc.plan.Fills, curSources, synced) {
		rc.changed[t] = true
	}
	for id := range loads {
		base, ok := inputs[id]
		if !ok {
			continue // a load that is gone: there is nothing to compare with, and no reason to hold a signal back
		}
		for t := range ChangedTypes(rc.plan.Fills, curSources, SourcesOf(base.Inputs)) {
			for key, b := range rc.base {
				if b.State.LoadID != id {
					continue
				}
				if m, ok := rc.cur[key]; ok && slices.Contains(m.Types, t) {
					rc.changed[t] = true
				}
			}
		}
	}
	return nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// guardedKeys are the keys whose newest stored measure the guard would hold back from this load: its mapping differs
// from the one planned now (another basis), or a source that fills one of its types came or went between the load it
// was measured on and this one. Selection reads them first (findings.SelectIn.Guarded).
func (rc *runCtx) guardedKeys(ctx context.Context, last map[string]findings.Measure) (map[string]bool, error) {
	planned := map[string]findings.Planned{}
	for _, p := range rc.plan.Measures {
		planned[p.Key] = p
	}
	loads := map[string]bool{}
	for _, m := range last {
		if m.State.LoadID != "" && m.State.LoadID != rc.state.LoadID {
			loads[m.State.LoadID] = true
		}
	}
	inputs, err := rc.r.db.ListFoundryLoadInputs(ctx, rc.ws, append([]string{rc.state.LoadID}, sortedKeys(loads)...))
	if err != nil {
		return nil, fmt.Errorf("read the loads' inputs: %w", err)
	}
	cur, haveCur := inputs[rc.state.LoadID]
	changed := map[string]map[string]bool{}
	if haveCur {
		for id := range loads {
			if base, ok := inputs[id]; ok {
				changed[id] = ChangedTypes(rc.plan.Fills, SourcesOf(cur.Inputs), SourcesOf(base.Inputs))
			}
		}
	}
	out := map[string]bool{}
	for key, m := range last {
		p, ok := planned[key]
		switch {
		case !ok || m.State == rc.state:
		case m.Basis != "" && m.Basis != p.Basis:
			out[key] = true
		case slices.ContainsFunc(p.Types, func(t string) bool { return changed[m.State.LoadID][t] }):
			out[key] = true
		}
	}
	return out, nil
}
