package findings

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// sampleCatalogue is the plan a recorded sample's engine returned (testdata), as the worker parses it.
func sampleCatalogue(t *testing.T, path string) (Plan, Day) {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	var rec struct {
		AskedOn string                     `json:"asked_on"`
		Plan    map[string]json.RawMessage `json:"plan"`
	}
	require.NoError(t, json.Unmarshal(b, &rec))
	rec.Plan["kind"] = json.RawMessage(`"measures"`)
	raw, err := json.Marshal(rec.Plan)
	require.NoError(t, err)
	plan, err := ParsePlan(raw)
	require.NoError(t, err)
	asked, err := ParseDay(rec.AskedOn)
	require.NoError(t, err)
	return plan, asked
}

// familyOrder is the families of picks in the order they first appear.
func familyOrder(ps []Planned) []model.FindingFamily {
	var out []model.FindingFamily
	for _, p := range ps {
		if !slices.Contains(out, p.Family) {
			out = append(out, p.Family)
		}
	}
	return out
}

// The first run of an ontology is run 0: the plan's rotation starts at the first family, so a catalogue is read in
// column order, whichever day it is asked on. A start taken from the day (20753 mod 17 = 13 for the samples' anchor)
// cut the outlier family of the Acme catalogue from the run: 18 cohort windows and 20 long series stood before it.
func TestTheFirstRunOfASampleCatalogueStartsAtTheFirstFamily(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		mustRead   []model.FindingFamily
	}{
		{"acme", "testdata/acme/anchor.json", []model.FindingFamily{model.FamilyVolume, model.FamilyBreaks, model.FamilyTrend, model.FamilyFreshness, model.FamilyCoverage, model.FamilyConcentration, model.FamilyOutlier}},
		{"vc", "testdata/vc/vc.noai.json", []model.FindingFamily{model.FamilyVolume, model.FamilyBreaks, model.FamilyTrend, model.FamilyFreshness, model.FamilyCoverage, model.FamilyConcentration, model.FamilyOutlier}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, asked := sampleCatalogue(t, tc.path)
			require.Greater(t, len(plan.Measures), MaxMeasuresPerRun)
			var first Selection
			for day := range 17 {
				sel := Select(SelectIn{Plan: plan, RunSeq: 0, AsOf: asked.Add(day), State: LoadState{testLoad, 1}})
				require.Len(t, sel.Picked, MaxMeasuresPerRun)
				if day == 0 {
					first = sel
				}
				require.Equal(t, first.Picked, sel.Picked, "the first run does not depend on the asked day")
			}
			order := familyOrder(first.Picked)
			for _, fam := range tc.mustRead {
				require.Contains(t, order, fam)
			}
			// the families appear in column order
			last := -1
			for _, fam := range order {
				at := slices.Index(model.FindingFamilies, fam)
				require.Greater(t, at, last, "%s comes after the families before it in the column order", fam)
				last = at
			}
			for _, p := range plan.Measures {
				if p.Family == model.FamilyOutlier {
					require.NotContains(t, first.Skipped, p.Key, "the outlier family is read in the first run")
				}
			}
		})
	}
}

// wide is a catalogue of n keys in each of the families no per-family bound cuts, each key a type of its own.
func wide(n int) (Plan, []model.FindingFamily) {
	fams := []model.FindingFamily{model.FamilyVolume, model.FamilyBreaks, model.FamilyFreshness, model.FamilyCoverage,
		model.FamilyConcentration, model.FamilyOutlier, model.FamilyHub, model.FamilySourceGap}
	var plan Plan
	for _, f := range fams {
		for i := range n {
			p := planned(fmt.Sprintf("%s|T%03d", f, i), f, uint32(1+i%3), false, TerminalStore)
			p.Types = []string{fmt.Sprintf("T%03d", i)}
			plan.Measures = append(plan.Measures, p)
		}
	}
	return plan, fams
}

// Whatever starts the rotation, a catalogue wider than a run is read whole in ceil(keys / 200) runs, one load state
// after another on one asked day (the sample company's): no family is starved, and a run goes on in the families where
// the one before stopped.
func TestAWideCatalogueIsReadWholeWhateverStartsTheRotation(t *testing.T) {
	plan, fams := wide(75)
	runs := (len(plan.Measures) + MaxMeasuresPerRun - 1) / MaxMeasuresPerRun
	for start := range len(model.FindingFamilies) {
		last := map[string]Measure{}
		read := map[string]bool{}
		for run := range runs {
			state := LoadState{testLoad, uint64(run + 1)}
			// the first run starts the rotation at start, the runs after it at the asked day's
			seq := 13
			if run == 0 {
				seq = start
			}
			sel := Select(SelectIn{Plan: plan, RunSeq: seq, Last: last, State: state, AsOf: today})
			require.Len(t, sel.Picked, min(MaxMeasuresPerRun, len(plan.Measures)-len(read)), "start %d run %d", start, run)
			for _, p := range sel.Picked {
				require.False(t, read[p.Key], "start %d: run %d reads %s again before every key was read", start, run, p.Key)
				read[p.Key] = true
				last[p.Key] = Measure{Key: p.Key, Identity: p.Identity, Family: p.Family, State: state, AskedOn: today}
			}
		}
		require.Len(t, read, len(plan.Measures), "start %d: every key of %d families is read in %d runs", start, len(fams), runs)
	}
}

// Keys behind open findings still go first in a wide catalogue's first run, and the keys the source-change guard holds
// back take at most half of it.
func TestAWideCatalogueKeepsOpenFindingsFirstAndGuardedKeysToHalfARun(t *testing.T) {
	plan, _ := wide(75)
	open := map[string]bool{}
	var openKeys []string
	for _, p := range plan.Measures {
		if p.Family == model.FamilyHub && len(openKeys) < 5 {
			open[p.Identity] = true
			openKeys = append(openKeys, p.Key)
		}
	}
	last, guarded := map[string]Measure{}, map[string]bool{}
	for _, p := range plan.Measures {
		if p.Family == model.FamilyBreaks || p.Family == model.FamilyFreshness {
			last[p.Key] = Measure{Key: p.Key, Identity: p.Identity, Family: p.Family, State: oldState, AskedOn: today.Add(-7)}
			guarded[p.Key] = true
		}
	}
	require.Greater(t, len(guarded), MaxMeasuresPerRun/2)
	sel := Select(SelectIn{Plan: plan, RunSeq: 0, Open: open, Guarded: guarded, Last: last, State: newState, AsOf: today})
	require.Len(t, sel.Picked, MaxMeasuresPerRun)
	var got []string
	nGuarded, nNever := 0, 0
	for _, p := range sel.Picked {
		got = append(got, p.Key)
		if guarded[p.Key] {
			nGuarded++
		} else if _, measured := last[p.Key]; !measured {
			nNever++
		}
	}
	require.ElementsMatch(t, openKeys, got[:len(openKeys)], "keys behind open findings first")
	require.Equal(t, MaxMeasuresPerRun/2, nGuarded, "guarded keys take half a run")
	require.Equal(t, MaxMeasuresPerRun/2, nNever, "the rest are keys never measured (the open ones among them)")
}
